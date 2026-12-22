package nodebrowser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/browsersite"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func withLinuxBrowser(t *testing.T) {
	t.Helper()
	oldOS := browserOS
	browserOS = "linux"
	invalidateCDPCache()
	cdpSessions.reset()
	t.Cleanup(func() {
		browserOS = oldOS
		invalidateCDPCache()
		cdpSessions.reset()
	})
}

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := range 4 {
		for x := range 4 {
			img.Set(x, y, color.RGBA{R: 30, G: 120, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fakeCDPServer is an in-process loopback HTTP (/json/version) + WebSocket CDP emulator for deterministic -race tests.
type fakeCDPServer struct {
	srv *httptest.Server

	mu               sync.Mutex
	versionHits      int
	versionBrowser   string
	wsURLOverride    string
	nextTargetNum    int
	nextSessionNum   int
	targets          map[string]*fakeCDPTarget // targetId -> state
	sessions         map[string]string         // cdpSessionId -> targetId
	closedTargets    []string
	attachedTargets  []string
	detachedSessions []string
	methodsSeen      []fakeCDPCall
	downloadDir      string
	cookies          []cdpFullCookie
	failStorageGet   bool
	failStorageSet   bool
	failStorageClr   bool
	failGetTargets   bool
	pngB64           string

	// Optional hook invoked when Runtime.evaluate runs on the script runner target.
	// It receives a helper to emit events (bindingCalled / consoleAPICalled) and resolve calls.
	onRunnerEval func(ctx context.Context, conn *fakeCDPConn, runnerSID string, expr string) (json.RawMessage, error)
	// Optional hook invoked on Page.navigate for a tab.
	onNavigate func(ctx context.Context, conn *fakeCDPConn, tabSID, targetURL string) (map[string]any, error)
	// Optional hook invoked on Page.captureScreenshot for a tab.
	onScreenshot func(ctx context.Context, conn *fakeCDPConn, tabSID string)
}

type fakeCDPTarget struct {
	id         string
	url        string
	title      string
	snapshot   string
	needsLogin bool
	reason     string
	mainFrame  string
	fetchOn    bool
}

type fakeCDPCall struct {
	SessionID string
	Method    string
	Params    map[string]any
}

type fakeCDPConn struct {
	ws           *websocket.Conn
	writeMu      sync.Mutex
	resolveMu    sync.Mutex
	resolves     map[int64]chan fakeResolve
	autoAttachOn bool
	connSessions map[string]struct{} // guarded by fakeCDPServer.mu
}

func (c *fakeCDPConn) explicitSessionFor(f *fakeCDPServer, tid string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for s := range c.connSessions {
		if f.sessions[s] == tid && strings.HasPrefix(s, "sid-") {
			return s
		}
	}
	return ""
}

type fakeResolve struct {
	ok      bool
	payload json.RawMessage
}

func (c *fakeCDPConn) sendJSON(ctx context.Context, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.ws.Write(ctx, websocket.MessageText, raw)
}

func (c *fakeCDPConn) emitEvent(ctx context.Context, sid, method string, params any) error {
	msg := map[string]any{"method": method, "params": params}
	if sid != "" {
		msg["sessionId"] = sid
	}
	return c.sendJSON(ctx, msg)
}

func (c *fakeCDPConn) callHostBinding(ctx context.Context, runnerSID string, id int64, op, page string, args ...any) (fakeResolve, error) {
	ch := make(chan fakeResolve, 1)
	c.resolveMu.Lock()
	c.resolves[id] = ch
	c.resolveMu.Unlock()
	payload, _ := json.Marshal(map[string]any{"id": id, "op": op, "page": page, "args": args})
	if err := c.emitEvent(ctx, runnerSID, "Runtime.bindingCalled", map[string]any{
		"name":    "__personaCdpHost",
		"payload": string(payload),
	}); err != nil {
		return fakeResolve{}, err
	}
	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return fakeResolve{}, ctx.Err()
	}
}

func newFakeCDPServer(t *testing.T) *fakeCDPServer {
	t.Helper()
	f := &fakeCDPServer{
		versionBrowser: "HeadlessChrome/131.0.6778.0",
		targets: map[string]*fakeCDPTarget{
			"user-existing-tab": {id: "user-existing-tab", url: "https://private.user.local/mail", title: "User Mail", mainFrame: "frame-user"},
		},
		sessions: map[string]string{},
		pngB64:   base64.StdEncoding.EncodeToString(testPNGBytes(t)),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", f.handleVersion)
	mux.HandleFunc("/devtools/browser/test", f.handleWS)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCDPServer) port() int {
	_, portStr, _ := net.SplitHostPort(strings.TrimPrefix(f.srv.URL, "http://"))
	p, _ := strconv.Atoi(portStr)
	return p
}

func (f *fakeCDPServer) handleVersion(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.versionHits++
	browser := f.versionBrowser
	wsURL := f.wsURLOverride
	f.mu.Unlock()
	if wsURL == "" {
		wsURL = "ws://" + strings.TrimPrefix(f.srv.URL, "http://") + "/devtools/browser/test"
	}
	_ = json.NewEncoder(w).Encode(map[string]string{
		"Browser":              browser,
		"Protocol-Version":     "1.3",
		"webSocketDebuggerUrl": wsURL,
	})
}

func (f *fakeCDPServer) handleWS(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close(websocket.StatusNormalClosure, "")
	fc := &fakeCDPConn{
		ws:           ws,
		resolves:     map[int64]chan fakeResolve{},
		connSessions: map[string]struct{}{},
	}
	defer func() {
		f.mu.Lock()
		for s := range fc.connSessions {
			delete(f.sessions, s)
		}
		f.mu.Unlock()
	}()
	ctx := r.Context()
	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var req struct {
			ID        int64           `json:"id"`
			Method    string          `json:"method"`
			Params    json.RawMessage `json:"params"`
			SessionID string          `json:"sessionId"`
		}
		if json.Unmarshal(data, &req) != nil {
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(req.Params, &p)
		f.mu.Lock()
		f.methodsSeen = append(f.methodsSeen, fakeCDPCall{SessionID: req.SessionID, Method: req.Method, Params: p})
		f.mu.Unlock()

		// Handle async runner evaluate on its own goroutine so binding calls can interleave on the same WS.
		if req.Method == "Runtime.evaluate" {
			expr, _ := p["expression"].(string)
			if strings.Contains(expr, "globalThis.__personaResolve(") {
				f.handleResolveEval(fc, expr)
				_ = fc.sendJSON(ctx, map[string]any{"id": req.ID, "result": map[string]any{"result": map[string]any{"type": "undefined"}}})
				continue
			}
			if strings.Contains(expr, "globalThis.__personaCdpHost") {
				wg.Add(1)
				go func(reqID int64, sid, scriptExpr string) {
					defer wg.Done()
					f.mu.Lock()
					hook := f.onRunnerEval
					f.mu.Unlock()
					var val json.RawMessage = json.RawMessage(`{"value":"ok"}`)
					var runErr error
					if hook != nil {
						val, runErr = hook(ctx, fc, sid, scriptExpr)
					}
					if runErr != nil {
						_ = fc.sendJSON(ctx, map[string]any{
							"id": reqID,
							"result": map[string]any{
								"exceptionDetails": map[string]any{"text": runErr.Error()},
							},
						})
						return
					}
					_ = fc.sendJSON(ctx, map[string]any{
						"id": reqID,
						"result": map[string]any{
							"result": map[string]any{"type": "object", "value": val},
						},
					})
				}(req.ID, req.SessionID, expr)
				continue
			}
		}

		res, rpcErr := f.dispatch(ctx, fc, req.SessionID, req.Method, req.Params)
		if rpcErr != nil {
			_ = fc.sendJSON(ctx, map[string]any{"id": req.ID, "error": rpcErr})
		} else {
			if res == nil {
				res = map[string]any{}
			}
			_ = fc.sendJSON(ctx, map[string]any{"id": req.ID, "result": res})
		}
	}
}

func (f *fakeCDPServer) handleResolveEval(fc *fakeCDPConn, expr string) {
	// Parse globalThis.__personaResolve(<id>, <true|false>, <json>)
	inner := strings.TrimPrefix(expr, "globalThis.__personaResolve(")
	inner = strings.TrimSuffix(inner, ")")
	parts := strings.SplitN(inner, ", ", 3)
	if len(parts) != 3 {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil {
		return
	}
	ok := strings.TrimSpace(parts[1]) == "true"
	fc.resolveMu.Lock()
	ch := fc.resolves[id]
	delete(fc.resolves, id)
	fc.resolveMu.Unlock()
	if ch != nil {
		ch <- fakeResolve{ok: ok, payload: json.RawMessage(parts[2])}
	}
}

func (f *fakeCDPServer) targetForSessionLocked(sid string) *fakeCDPTarget {
	tid := f.sessions[sid]
	return f.targets[tid]
}

func (f *fakeCDPServer) dispatch(ctx context.Context, fc *fakeCDPConn, sid, method string, rawParams json.RawMessage) (any, *cdpRPCError) {
	var p map[string]any
	_ = json.Unmarshal(rawParams, &p)

	switch method {
	case "Target.createTarget":
		f.mu.Lock()
		f.nextTargetNum++
		tid := fmt.Sprintf("target-%d", f.nextTargetNum)
		u, _ := p["url"].(string)
		f.targets[tid] = &fakeCDPTarget{
			id:        tid,
			url:       u,
			title:     "Blank",
			snapshot:  `[ref=1] button "Continue"`,
			mainFrame: "frame-" + tid,
		}
		var autoSID string
		if fc.autoAttachOn {
			f.nextSessionNum++
			autoSID = fmt.Sprintf("auto-create-sid-%d", f.nextSessionNum)
			f.sessions[autoSID] = tid
			fc.connSessions[autoSID] = struct{}{}
		}
		f.mu.Unlock()
		if autoSID != "" {
			_ = fc.emitEvent(ctx, "", "Target.attachedToTarget", map[string]any{
				"sessionId":          autoSID,
				"waitingForDebugger": true,
				"targetInfo": map[string]any{
					"targetId": tid,
					"type":     "page",
					"url":      u,
				},
			})
		}
		return map[string]any{"targetId": tid}, nil

	case "Target.attachToTarget":
		tid, _ := p["targetId"].(string)
		f.mu.Lock()
		tgt := f.targets[tid]
		if tgt == nil {
			f.mu.Unlock()
			return nil, &cdpRPCError{Code: -32000, Message: "No target with given id"}
		}
		f.nextSessionNum++
		newSID := fmt.Sprintf("sid-%d", f.nextSessionNum)
		f.sessions[newSID] = tid
		fc.connSessions[newSID] = struct{}{}
		f.attachedTargets = append(f.attachedTargets, tid)
		tgtURL := tgt.url
		f.mu.Unlock()
		// Real Chromium emits Target.attachedToTarget(waitingForDebugger: false) immediately before the RPC reply.
		_ = fc.emitEvent(ctx, "", "Target.attachedToTarget", map[string]any{
			"sessionId":          newSID,
			"waitingForDebugger": false,
			"targetInfo": map[string]any{
				"targetId": tid,
				"type":     "page",
				"url":      tgtURL,
			},
		})
		return map[string]any{"sessionId": newSID}, nil

	case "Target.detachFromTarget":
		detSID, _ := p["sessionId"].(string)
		f.mu.Lock()
		var tid string
		if detSID != "" {
			tid = f.sessions[detSID]
			delete(f.sessions, detSID)
			delete(fc.connSessions, detSID)
			f.detachedSessions = append(f.detachedSessions, detSID)
		}
		f.mu.Unlock()
		if detSID != "" && tid != "" {
			_ = fc.emitEvent(ctx, "", "Target.detachedFromTarget", map[string]any{
				"sessionId": detSID,
				"targetId":  tid,
			})
		}
		return map[string]any{}, nil

	case "Target.setAutoAttach":
		autoAttach, _ := p["autoAttach"].(bool)
		fc.autoAttachOn = autoAttach
		if autoAttach {
			type existingTarget struct {
				id  string
				url string
			}
			f.mu.Lock()
			existing := make([]existingTarget, 0, len(f.targets))
			for _, tgt := range f.targets {
				existing = append(existing, existingTarget{id: tgt.id, url: tgt.url})
			}
			f.mu.Unlock()
			// Faithfully simulate real Chromium: Target.setAutoAttach emits Target.attachedToTarget with
			// waitingForDebugger: false for all pre-existing targets (including user-existing-tab).
			for _, tgt := range existing {
				f.mu.Lock()
				f.nextSessionNum++
				autoSID := fmt.Sprintf("auto-existing-sid-%d", f.nextSessionNum)
				f.sessions[autoSID] = tgt.id
				fc.connSessions[autoSID] = struct{}{}
				f.mu.Unlock()
				_ = fc.emitEvent(ctx, "", "Target.attachedToTarget", map[string]any{
					"sessionId":          autoSID,
					"waitingForDebugger": false,
					"targetInfo": map[string]any{
						"targetId": tgt.id,
						"type":     "page",
						"url":      tgt.url,
					},
				})
			}
		}
		return map[string]any{}, nil

	case "Target.getTargets":
		f.mu.Lock()
		if f.failGetTargets {
			f.mu.Unlock()
			return nil, &cdpRPCError{Code: -32000, Message: "Target.getTargets failed"}
		}
		infos := make([]map[string]any, 0, len(f.targets))
		for _, tgt := range f.targets {
			infos = append(infos, map[string]any{
				"targetId": tgt.id,
				"type":     "page",
				"url":      tgt.url,
				"title":    tgt.title,
			})
		}
		f.mu.Unlock()
		return map[string]any{"targetInfos": infos}, nil

	case "Target.closeTarget":
		tid, _ := p["targetId"].(string)
		f.mu.Lock()
		delete(f.targets, tid)
		f.closedTargets = append(f.closedTargets, tid)
		var detached []string
		for s, target := range f.sessions {
			if target == tid {
				if _, onConn := fc.connSessions[s]; onConn {
					detached = append(detached, s)
					delete(fc.connSessions, s)
				}
				delete(f.sessions, s)
			}
		}
		f.mu.Unlock()
		// Real Chromium unconditionally emits Target.detachedFromTarget for each attached flatten session on close,
		// without emitting Target.targetDestroyed unless Target.setDiscoverTargets was enabled.
		for _, dsid := range detached {
			_ = fc.emitEvent(ctx, "", "Target.detachedFromTarget", map[string]any{
				"sessionId": dsid,
				"targetId":  tid,
			})
		}
		return map[string]any{"success": true}, nil

	case "Browser.setDownloadBehavior":
		f.mu.Lock()
		f.downloadDir, _ = p["downloadPath"].(string)
		f.mu.Unlock()
		return map[string]any{}, nil

	case "Page.enable", "Runtime.enable", "Runtime.addBinding", "Runtime.runIfWaitingForDebugger", "Input.dispatchMouseEvent", "Input.dispatchKeyEvent", "Input.insertText":
		return map[string]any{}, nil

	case "Page.getFrameTree":
		f.mu.Lock()
		tgt := f.targetForSessionLocked(sid)
		f.mu.Unlock()
		if tgt == nil {
			return nil, &cdpRPCError{Code: -32000, Message: "unknown session"}
		}
		return map[string]any{"frameTree": map[string]any{"frame": map[string]any{"id": tgt.mainFrame, "url": tgt.url}}}, nil

	case "Fetch.enable":
		f.mu.Lock()
		if tgt := f.targetForSessionLocked(sid); tgt != nil {
			tgt.fetchOn = true
		}
		f.mu.Unlock()
		return map[string]any{}, nil

	case "Fetch.disable":
		f.mu.Lock()
		if tgt := f.targetForSessionLocked(sid); tgt != nil {
			tgt.fetchOn = false
		}
		f.mu.Unlock()
		return map[string]any{}, nil

	case "Fetch.continueRequest", "Fetch.failRequest":
		return map[string]any{}, nil

	case "Page.navigate":
		targetURL, _ := p["url"].(string)
		f.mu.Lock()
		hook := f.onNavigate
		f.mu.Unlock()
		if hook != nil {
			res, err := hook(ctx, fc, sid, targetURL)
			if err != nil {
				return nil, &cdpRPCError{Code: -32000, Message: err.Error()}
			}
			return res, nil
		}
		f.mu.Lock()
		if tgt := f.targetForSessionLocked(sid); tgt != nil {
			tgt.url = targetURL
			tgt.title = "Title for " + targetURL
		}
		f.mu.Unlock()
		_ = fc.emitEvent(ctx, sid, "Page.loadEventFired", map[string]any{})
		return map[string]any{"frameId": "main"}, nil

	case "Page.captureScreenshot":
		f.mu.Lock()
		shotHook := f.onScreenshot
		f.mu.Unlock()
		if shotHook != nil {
			shotHook(ctx, fc, sid)
		}
		return map[string]any{"data": f.pngB64}, nil

	case "Page.getLayoutMetrics":
		return map[string]any{"cssLayoutViewport": map[string]any{"clientWidth": 1280, "clientHeight": 800}}, nil

	case "Runtime.evaluate":
		expr, _ := p["expression"].(string)
		f.mu.Lock()
		tgt := f.targetForSessionLocked(sid)
		f.mu.Unlock()
		if tgt == nil {
			return nil, &cdpRPCError{Code: -32000, Message: "unknown session"}
		}
		switch {
		case strings.Contains(expr, "location.href") && strings.Contains(expr, "document.title"):
			return map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{"url": tgt.url, "title": tgt.title}}}, nil
		case strings.Contains(expr, "globalThis.__personaRefs = refs"):
			return map[string]any{"result": map[string]any{"type": "string", "value": tgt.snapshot}}, nil
		case strings.Contains(expr, "needs_login"):
			return map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{"needs_login": tgt.needsLogin, "reason": tgt.reason}}}, nil
		case strings.Contains(expr, "el.scrollIntoView") && strings.Contains(expr, "getBoundingClientRect"):
			return map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{"ok": true, "x": 100, "y": 200}}}, nil
		case strings.Contains(expr, "isContentEditable"):
			return map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{"ok": true}}}, nil
		default:
			return map[string]any{"result": map[string]any{"type": "string", "value": "eval:" + expr}}, nil
		}

	case "Storage.getCookies":
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failStorageGet {
			return nil, &cdpRPCError{Code: -32601, Message: "Storage.getCookies unsupported"}
		}
		return map[string]any{"cookies": append([]cdpFullCookie(nil), f.cookies...)}, nil

	case "Network.getAllCookies":
		f.mu.Lock()
		defer f.mu.Unlock()
		return map[string]any{"cookies": append([]cdpFullCookie(nil), f.cookies...)}, nil

	case "Storage.setCookies":
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failStorageSet {
			return nil, &cdpRPCError{Code: -32601, Message: "Storage.setCookies failed with secret-leak-check"}
		}
		var in struct {
			Cookies []cdpFullCookie `json:"cookies"`
		}
		_ = json.Unmarshal(rawParams, &in)
		f.cookies = append(f.cookies, in.Cookies...)
		return map[string]any{}, nil

	case "Network.setCookies":
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failStorageSet {
			return nil, &cdpRPCError{Code: -32000, Message: "Network.setCookies failed echoing s3cr3t-cookie-val"}
		}
		var in struct {
			Cookies []cdpFullCookie `json:"cookies"`
		}
		_ = json.Unmarshal(rawParams, &in)
		f.cookies = append(f.cookies, in.Cookies...)
		return map[string]any{}, nil

	case "Storage.clearCookies":
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failStorageClr {
			return nil, &cdpRPCError{Code: -32601, Message: "Storage.clearCookies unsupported"}
		}
		f.cookies = nil
		return map[string]any{}, nil

	case "Network.deleteCookies":
		var in struct {
			Name   string `json:"name"`
			Domain string `json:"domain"`
			Path   string `json:"path"`
		}
		_ = json.Unmarshal(rawParams, &in)
		f.mu.Lock()
		kept := f.cookies[:0]
		for _, c := range f.cookies {
			if c.Name == in.Name && c.Domain == in.Domain && (c.Path == in.Path || (c.Path == "" && in.Path == "/")) {
				continue
			}
			kept = append(kept, c)
		}
		f.cookies = kept
		f.mu.Unlock()
		return map[string]any{}, nil
	}
	return nil, &cdpRPCError{Code: -32601, Message: "unknown method " + method}
}

func TestLoopbackCDPConfigAndAntiSSRF(t *testing.T) {
	// Valid loopback URLs.
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"http://127.0.0.1:9222", "http://127.0.0.1:9222"},
		{"http://127.0.0.1:9222/", "http://127.0.0.1:9222"},
		{"http://localhost:9333", "http://localhost:9333"},
		{"http://[::1]:9444", "http://[::1]:9444"},
	} {
		cfg, err := parseLoopbackCDPURL(tc.in)
		if err != nil || cfg.BaseURL != tc.want {
			t.Fatalf("parseLoopbackCDPURL(%q) = (%+v, %v), want %q", tc.in, cfg, err, tc.want)
		}
	}

	// Rejected non-loopback / malformed / SSRF discovery URLs.
	for _, bad := range []string{
		"",
		"http://192.0.2.5:9222",
		"http://198.51.100.1:9222",
		"http://8.8.8.8:9222",
		"http://0.0.0.0:9222",
		"http://[::]:9222",
		"http://example.com:9222",
		"http://localhost.evil.test:9222",
		"https://127.0.0.1:9222",
		"file:///etc/passwd",
		"ws://127.0.0.1:9222/devtools/browser/1",
		"http://user:pass@127.0.0.1:9222",
		"http://127.0.0.1:9222/json/version",
		"http://127.0.0.1:9222/?x=1",
		"http://127.0.0.1:9222/#frag",
		"http://127.0.0.1",
		"http://127.0.0.1:0",
		"http://127.0.0.1:65536",
		"http://127.0.0.1:-1",
		"http://[::ffff:127.0.0.1]:9222",
		"http://[::ffff:198.51.100.1]:9222",
	} {
		if cfg, err := parseLoopbackCDPURL(bad); err == nil {
			t.Fatalf("parseLoopbackCDPURL(%q) unexpectedly succeeded: %+v", bad, cfg)
		}
	}

	// Precedence: PERSONA_BROWSER_CDP_URL overrides PERSONA_BROWSER_CDP_PORT (and invalid URL fails closed).
	t.Setenv(envBrowserCDPPort, "9222")
	t.Setenv(envBrowserCDPURL, "http://[::1]:9555")
	cfg, ok, err := loadCDPConfig()
	if err != nil || !ok || cfg.BaseURL != "http://[::1]:9555" {
		t.Fatalf("precedence valid URL = (%+v, %v, %v)", cfg, ok, err)
	}
	t.Setenv(envBrowserCDPURL, "http://198.51.100.2:9222")
	if _, ok, err := loadCDPConfig(); !ok || err == nil {
		t.Fatalf("invalid URL must fail closed even when valid port is set: ok=%v err=%v", ok, err)
	}
	t.Setenv(envBrowserCDPURL, "")
	t.Setenv(envBrowserCDPPort, "70000")
	if _, ok, err := loadCDPConfig(); !ok || err == nil {
		t.Fatalf("out-of-range port must fail: ok=%v err=%v", ok, err)
	}

	// DNS rebinding / /etc/hosts hijacking of localhost -> non-loopback IP MUST be blocked in dialLoopback.
	oldLookup := cdpLookupIPAddr
	t.Cleanup(func() { cdpLookupIPAddr = oldLookup })
	cdpLookupIPAddr = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{
			{IP: net.ParseIP("127.0.0.1")},
			{IP: net.ParseIP("203.0.113.99")},
		}, nil
	}
	if conn, err := dialLoopback(context.Background(), "tcp", "localhost:9222"); err == nil {
		conn.Close()
		t.Fatal("dialLoopback allowed localhost resolving to non-loopback IP")
	}
	if conn, err := dialLoopback(context.Background(), "tcp", "169.254.169.254:80"); err == nil {
		conn.Close()
		t.Fatal("dialLoopback allowed metadata IP")
	}

	// Non-loopback / malformed / cross-port / non-/devtools/ webSocketDebuggerUrl rejected.
	for _, badWS := range []string{
		"",
		"ws://203.0.113.5:9222/devtools/browser/1",
		"ws://evil.example:9222/devtools/browser/1",
		"wss://127.0.0.1:9222/devtools/browser/1",
		"http://127.0.0.1:9222/devtools/browser/1",
		"ws://user:pass@127.0.0.1:9222/devtools/browser/1",
		"ws://127.0.0.1/devtools/browser/1",
		"ws://[::ffff:127.0.0.1]:9222/devtools/browser/1",
		"ws://127.0.0.1:9222/not-devtools/1",
		"ws://127.0.0.1:9222/devtools/../secret",
		"ws://127.0.0.1:9222/devtools/browser/1?token=1",
		"ws://127.0.0.1:9222/devtools/browser/1#frag",
		"ws://127.0.0.1:9999/devtools/browser/1",
	} {
		if u, err := validateLoopbackWSURL(badWS, 9222); err == nil {
			t.Fatalf("validateLoopbackWSURL(%q, 9222) unexpectedly succeeded: %v", badWS, u)
		}
	}
	if u, err := validateLoopbackWSURL("ws://127.0.0.1:9222/devtools/browser/1", 9222); err != nil || u.String() != "ws://127.0.0.1:9222/devtools/browser/1" {
		t.Fatalf("valid WS URL rejected: (%v, %v)", u, err)
	}

	// HTTP 302 redirect off loopback MUST be refused.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer redirSrv.Close()
	redirCfg, err := parseLoopbackCDPURL(redirSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := discoverCDP(context.Background(), redirCfg); err == nil || !strings.Contains(err.Error(), "redirects are not allowed") {
		t.Fatalf("redirect should be blocked, got err=%v", err)
	}

	// Oversized /json/version (> 64 KiB) rejected.
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("a"), cdpVersionMaxBytes+64))
	}))
	defer bigSrv.Close()
	bigCfg, _ := parseLoopbackCDPURL(bigSrv.URL)
	if _, err := discoverCDP(context.Background(), bigCfg); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized /json/version should fail, got err=%v", err)
	}
}

func TestLinuxCDPStatusCacheAndLifecycle(t *testing.T) {
	withLinuxBrowser(t)
	ctx := context.Background()

	// 1. Unset -> zero proto.Browser{}, zero sockets opened.
	t.Setenv(envBrowserCDPURL, "")
	t.Setenv(envBrowserCDPPort, "")
	oldLookup := cdpLookupIPAddr
	lookupCalled := false
	cdpLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		lookupCalled = true
		return oldLookup(ctx, host)
	}
	t.Cleanup(func() { cdpLookupIPAddr = oldLookup })
	if got := Status(ctx); !reflect.DeepEqual(got, proto.Browser{}) || lookupCalled {
		t.Fatalf("unset Linux status = %+v (lookup=%v), want zero proto.Browser", got, lookupCalled)
	}

	// 2. Invalid/non-loopback -> Installed+SetUp true, Ready false, clear Note.
	t.Setenv(envBrowserCDPURL, "http://192.0.2.9:9222")
	got := Status(ctx)
	if got.Backend != "cdp" || !got.Installed || !got.SetUp || got.Analytics != "off" || got.Ready || !strings.Contains(got.Note, "127.0.0.1") {
		t.Fatalf("invalid config status = %+v", got)
	}

	// 3. Reachable fake CDP server + cache TTL + cache invalidation on endpoint change.
	fake := newFakeCDPServer(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	oldNow := cdpNow
	cdpNow = func() time.Time { return now }
	t.Cleanup(func() { cdpNow = oldNow })

	t.Setenv(envBrowserCDPURL, "")
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	got = Status(ctx)
	if got.Backend != "cdp" || !got.Installed || !got.SetUp || got.Analytics != "off" || !got.Ready || got.Version != "HeadlessChrome/131.0.6778.0" || got.Note != "" {
		t.Fatalf("reachable status = %+v", got)
	}
	// Cached within TTL: /json/version hit count stays 1.
	now = now.Add(10 * time.Second)
	_ = Status(ctx)
	fake.mu.Lock()
	hits := fake.versionHits
	fake.mu.Unlock()
	if hits != 1 {
		t.Fatalf("expected 1 /json/version hit within cache TTL, got %d", hits)
	}
	// After cache invalidation, probes again.
	invalidateCDPCache()
	_ = Status(ctx)
	fake.mu.Lock()
	hits = fake.versionHits
	fake.mu.Unlock()
	if hits != 2 {
		t.Fatalf("expected 2 /json/version hits after invalidation, got %d", hits)
	}

	// 3b. Caller-canceled context must NOT pollute negative cache.
	invalidateCDPCache()
	canceledCtx, cancelNow := context.WithCancel(ctx)
	cancelNow()
	if canceledGot := Status(canceledCtx); canceledGot.Ready {
		t.Fatalf("canceled status unexpectedly ready: %+v", canceledGot)
	}
	if afterCancel := Status(ctx); !afterCancel.Ready {
		t.Fatalf("canceled probe poisoned cache: %+v", afterCancel)
	}

	// 4. Non-loopback host AND cross-port webSocketDebuggerUrl returned by server -> Ready false.
	fake.mu.Lock()
	fake.wsURLOverride = fmt.Sprintf("ws://203.0.113.5:%d/devtools/browser/evil", fake.port())
	fake.mu.Unlock()
	invalidateCDPCache()
	got = Status(ctx)
	if got.Ready || !strings.Contains(got.Note, "loopback") {
		t.Fatalf("non-loopback ws url must fail status: %+v", got)
	}
	fake.mu.Lock()
	fake.wsURLOverride = fmt.Sprintf("ws://127.0.0.1:%d/devtools/browser/evil", (fake.port()%60000)+1000)
	fake.mu.Unlock()
	invalidateCDPCache()
	got = Status(ctx)
	if got.Ready || !strings.Contains(got.Note, "does not match configured port") {
		t.Fatalf("cross-port ws url must fail status: %+v", got)
	}

	// 5. Unreachable loopback port -> Ready false + actionable Note naming loopback URL.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	t.Setenv(envBrowserCDPPort, strconv.Itoa(closedPort))
	got = Status(ctx)
	if got.Backend != "cdp" || !got.Installed || !got.SetUp || got.Ready || !strings.Contains(got.Note, fmt.Sprintf("127.0.0.1:%d", closedPort)) {
		t.Fatalf("unreachable status = %+v", got)
	}

	// 6. Install / Open / Cancel on Linux return clean Linux CDP message and never touch egoJob.
	if _, err := Install(ctx); err == nil || !strings.Contains(err.Error(), "PERSONA_BROWSER_CDP_PORT") {
		t.Fatalf("Linux Install err = %v", err)
	}
	if _, err := Open(ctx); err == nil || !strings.Contains(err.Error(), "PERSONA_BROWSER_CDP_PORT") {
		t.Fatalf("Linux Open err = %v", err)
	}
	canceled := Cancel(ctx)
	if canceled.Job != nil || canceled.Note == "" {
		t.Fatalf("Linux Cancel = %+v", canceled)
	}
}

func TestLinuxCDPCallIsolationLookProbeScriptAndGuards(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()

	// 1. Fail closed when p.Secrets != nil (zero CDP calls made).
	secParams, _ := json.Marshal(map[string]any{
		"session": "s-sec",
		"script":  "return 1",
		"secrets": proto.BrowserSecretFill{Ticket: "t1", Site: "https://example.com"},
	})
	if _, err := Call(ctx, secParams); err == nil || !strings.Contains(err.Error(), "macOS ego lite") {
		t.Fatalf("Linux secrets must fail closed, got %v", err)
	}

	// 2. Session/tab isolation: two sessions get distinct created targets, never touching user-existing-tab.
	probe1, err := Call(ctx, json.RawMessage(`{"session":"sess-a","probe":true}`))
	if err != nil {
		t.Fatalf("probe sess-a: %v", err)
	}
	if !strings.Contains(string(probe1.Output), `"url":"about:blank"`) || probe1.Image != nil {
		t.Fatalf("probe1 = %+v", probe1)
	}
	if _, err := Call(ctx, json.RawMessage(`{"session":"sess-b","probe":true}`)); err != nil {
		t.Fatalf("probe sess-b: %v", err)
	}
	// Repeat sess-a: reuses existing target.
	if _, err := Call(ctx, json.RawMessage(`{"session":"sess-a","probe":true}`)); err != nil {
		t.Fatalf("probe sess-a repeat: %v", err)
	}
	stA := cdpSessions.get("sess-a").pages["p1"]
	stB := cdpSessions.get("sess-b").pages["p1"]
	if stA == "" || stB == "" || stA == stB || stA == "user-existing-tab" || stB == "user-existing-tab" {
		t.Fatalf("session tab isolation broken: stA=%q stB=%q", stA, stB)
	}
	fake.mu.Lock()
	for _, tid := range fake.attachedTargets {
		if tid == "user-existing-tab" {
			t.Fatalf("Persona touched user's unrelated tab!")
		}
	}
	fake.mu.Unlock()

	// 3. Look: snapshot + screenshot + needs_login detection.
	fake.mu.Lock()
	fake.targets[stA].url = "https://app.example.com/login"
	fake.targets[stA].title = "Sign In"
	fake.targets[stA].snapshot = `[ref=1] password "Password"`
	fake.targets[stA].needsLogin = true
	fake.targets[stA].reason = "password_form"
	fake.mu.Unlock()

	lookRes, err := Call(ctx, json.RawMessage(`{"session":"sess-a","look":true,"full":true}`))
	if err != nil {
		t.Fatalf("look: %v", err)
	}
	if lookRes.Image == nil || lookRes.Image.Data == "" {
		t.Fatalf("look missing screenshot image: %+v", lookRes)
	}
	var lookObj map[string]any
	if err := json.Unmarshal(lookRes.Output, &lookObj); err != nil {
		t.Fatal(err)
	}
	if lookObj["needs_login"] != true || lookObj["takeover_reason"] != "password_form" || lookObj["snapshot"] != `[ref=1] password "Password"` {
		t.Fatalf("look output = %+v", lookObj)
	}

	// 4. Script runner bridge: goto, snapshot, click, fill, press, evaluate, cdp (safe + blocked), newPage, console.log,
	// download behavior, and unconditional runner cleanup!
	fake.mu.Lock()
	fake.onRunnerEval = func(ctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		_ = fc.emitEvent(ctx, runnerSID, "Runtime.consoleAPICalled", map[string]any{
			"args": []map[string]any{{"value": "hello from script"}},
		})
		if r, err := fc.callHostBinding(ctx, runnerSID, 1, "goto", "p1", "https://allowed.example/dash"); err != nil || !r.ok {
			return nil, fmt.Errorf("goto failed: %v %+v", err, r)
		}
		if r, err := fc.callHostBinding(ctx, runnerSID, 2, "snapshot", "p1", map[string]any{"scope": "full_page"}); err != nil || !r.ok {
			return nil, fmt.Errorf("snapshot failed: %v %+v", err, r)
		}
		if r, err := fc.callHostBinding(ctx, runnerSID, 3, "click", "p1", "@1"); err != nil || !r.ok {
			return nil, fmt.Errorf("click failed: %v %+v", err, r)
		}
		if r, err := fc.callHostBinding(ctx, runnerSID, 4, "fill", "p1", "@1", "hello"); err != nil || !r.ok {
			return nil, fmt.Errorf("fill failed: %v %+v", err, r)
		}
		if r, err := fc.callHostBinding(ctx, runnerSID, 5, "press", "p1", "Enter"); err != nil || !r.ok {
			return nil, fmt.Errorf("press failed: %v %+v", err, r)
		}
		if r, err := fc.callHostBinding(ctx, runnerSID, 6, "evaluate", "p1", "() => 42", nil, true); err != nil || !r.ok {
			return nil, fmt.Errorf("evaluate failed: %v %+v", err, r)
		}
		// Safe CDP command allowed.
		if r, err := fc.callHostBinding(ctx, runnerSID, 7, "cdp", "p1", "Page.getLayoutMetrics", map[string]any{}); err != nil || !r.ok {
			return nil, fmt.Errorf("safe cdp failed: %v %+v", err, r)
		}
		// Cookie/credential, download escape, file upload, TLS weakening & global-control CDP commands MUST be blocked!
		for i, blocked := range []string{
			"Network.getAllCookies",
			"Network.getCookies",
			"Network.clearBrowserCookies",
			"Network.clearBrowserCache",
			"Network.setCookies",
			"Network.deleteCookies",
			"Network.setRequestInterception",
			"Page.setDownloadBehavior",
			"DOM.setFileInputFiles",
			"Storage.getCookies",
			"Storage.clearCookies",
			"DOMStorage.getDOMStorageItems",
			"IndexedDB.requestDatabase",
			"CacheStorage.requestCacheNames",
			"Security.setIgnoreCertificateErrors",
			"Browser.close",
			"Browser.setDownloadBehavior",
			"Target.getTargets",
			"Target.attachToTarget",
			"Target.closeTarget",
			"Target.createTarget",
			"Target.disposeBrowserContext",
		} {
			r, err := fc.callHostBinding(ctx, runnerSID, int64(100+i), "cdp", "p1", blocked, map[string]any{})
			if err != nil {
				return nil, err
			}
			if r.ok {
				return nil, fmt.Errorf("blocked CDP method %s was unexpectedly allowed", blocked)
			}
		}
		// task.newPage() creates a new isolated tab p2.
		r, err := fc.callHostBinding(ctx, runnerSID, 200, "newPage", "p1")
		if err != nil || !r.ok || string(r.payload) != `"p2"` {
			return nil, fmt.Errorf("newPage = (%+v, %v)", r, err)
		}
		return json.RawMessage(`{"value":{"done":true}}`), nil
	}
	fake.mu.Unlock()

	scriptRes, err := Call(ctx, json.RawMessage(`{"session":"sess-a","script":"return {done:true}","screenshot":true}`))
	if err != nil {
		t.Fatalf("script call: %v", err)
	}
	if scriptRes.Image == nil {
		t.Fatal("expected screenshot on script call")
	}
	var scriptObj map[string]any
	if err := json.Unmarshal(scriptRes.Output, &scriptObj); err != nil {
		t.Fatal(err)
	}
	if scriptObj["console"] != "hello from script" || scriptObj["url"] != "https://allowed.example/dash" {
		t.Fatalf("script output = %+v", scriptObj)
	}
	fake.mu.Lock()
	dlDir := fake.downloadDir
	closedCount := len(fake.closedTargets)
	fake.mu.Unlock()
	if !strings.HasSuffix(dlDir, "browser-downloads") {
		t.Fatalf("download dir not configured: %q", dlDir)
	}
	if closedCount == 0 {
		t.Fatal("ephemeral runner target was not closed in defer")
	}
}

func TestLinuxCDPSitePolicyAllowlistBlocksGotoAndFetchRedirects(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()

	// 1. Disallowed page.goto blocked BEFORE Page.navigate!
	fake.mu.Lock()
	fake.onRunnerEval = func(ctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		r, err := fc.callHostBinding(ctx, runnerSID, 1, "goto", "p1", "https://evil.example/steal")
		if err != nil {
			return nil, err
		}
		if r.ok {
			return nil, errors.New("disallowed goto unexpectedly succeeded")
		}
		return r.payload, nil
	}
	fake.mu.Unlock()

	_, err := Call(ctx, json.RawMessage(`{
		"session":"sess-guard",
		"script":"await page.goto('https://evil.example/steal')",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied || !strings.Contains(string(coded.Data), "https://evil.example") {
		t.Fatalf("disallowed goto err = %v, want browser_site_denied(https://evil.example)", err)
	}
	// Verify Page.navigate was never issued for evil.example.
	fake.mu.Lock()
	for _, c := range fake.methodsSeen {
		if c.Method == "Page.navigate" && c.Params["url"] == "https://evil.example/steal" {
			t.Fatal("Page.navigate was issued for disallowed URL")
		}
	}
	fake.mu.Unlock()

	// 2. Allowed goto that triggers a top-level Fetch.requestPaused redirect to a disallowed origin:
	// host MUST call Fetch.failRequest(BlockedByClient) and return browser_site_denied!
	failSeen := make(chan string, 1)
	continueSeen := make(chan string, 1)
	fake.mu.Lock()
	fake.onNavigate = func(ctx context.Context, fc *fakeCDPConn, tabSID, targetURL string) (map[string]any, error) {
		// Emit an allowed subresource pause + a disallowed top-level Document redirect pause.
		_ = fc.emitEvent(ctx, tabSID, "Fetch.requestPaused", map[string]any{
			"requestId":    "req-sub",
			"resourceType": "Script",
			"request":      map[string]any{"url": "https://cdn.other.example/app.js"},
		})
		_ = fc.emitEvent(ctx, tabSID, "Fetch.requestPaused", map[string]any{
			"requestId":    "req-redir",
			"resourceType": "Document",
			"request":      map[string]any{"url": "https://evil-redirect.example/auth"},
		})
		_ = fc.emitEvent(ctx, tabSID, "Page.loadEventFired", map[string]any{})
		return map[string]any{"frameId": "main"}, nil
	}
	fake.onRunnerEval = func(ctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		r, err := fc.callHostBinding(ctx, runnerSID, 1, "goto", "p1", "https://allowed.example/start")
		if err != nil {
			return nil, err
		}
		if !r.ok {
			return r.payload, nil
		}
		return json.RawMessage(`{"value":"done"}`), nil
	}
	fake.mu.Unlock()

	_, err = Call(ctx, json.RawMessage(`{
		"session":"sess-guard-redir",
		"script":"await page.goto('https://allowed.example/start')",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied || !strings.Contains(string(coded.Data), "https://evil-redirect.example") {
		t.Fatalf("redirect guard err = %v, want browser_site_denied(https://evil-redirect.example)", err)
	}
	fake.mu.Lock()
	for _, c := range fake.methodsSeen {
		if c.Method == "Fetch.failRequest" && c.Params["requestId"] == "req-redir" && c.Params["errorReason"] == "BlockedByClient" {
			select {
			case failSeen <- "req-redir":
			default:
			}
		}
		if c.Method == "Fetch.continueRequest" && c.Params["requestId"] == "req-sub" {
			select {
			case continueSeen <- "req-sub":
			default:
			}
		}
	}
	fake.mu.Unlock()
	select {
	case <-failSeen:
	default:
		t.Fatal("Fetch.failRequest(BlockedByClient) was not sent for disallowed redirect")
	}
	select {
	case <-continueSeen:
	default:
		t.Fatal("Fetch.continueRequest was not sent for subresource")
	}
}

func TestLinuxCDPCookiesListImportClearExportAndNoSecretLeak(t *testing.T) {
	withLinuxBrowser(t)
	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()

	future := float64(time.Now().Add(2 * time.Hour).Unix())
	// 1. Import cookies (1 valid domain, 1 valid host-only, 1 expired).
	importBody, _ := json.Marshal(map[string]any{
		"cookies": []proto.BrowserCookie{
			{Name: "sid", Value: "top-secret-token", Domain: ".example.com", Path: "/", Expires: future, Secure: true, HTTPOnly: true, SameSite: "Lax"},
			{Name: "host_tok", Value: "host-secret", Domain: "app.example.org", Path: "/api", Expires: future, HostOnly: true, Secure: true},
			{Name: "stale", Value: "old", Domain: "example.com", Expires: 100},
		},
	})
	imp, err := Cookies(ctx, "browser.cookies.import", importBody)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if imp.Imported != 2 || imp.Skipped != 1 || len(imp.Sites) != 2 {
		t.Fatalf("import = %+v", imp)
	}
	rawImp, _ := json.Marshal(imp)
	if strings.Contains(string(rawImp), "top-secret-token") || strings.Contains(string(rawImp), `"sid"`) {
		t.Fatalf("import inventory leaked value or name: %s", rawImp)
	}

	// 2. List with fallback when Storage.getCookies is unavailable.
	fake.mu.Lock()
	fake.failStorageGet = true
	fake.mu.Unlock()
	listed, err := Cookies(ctx, "browser.cookies.list", nil)
	if err != nil || len(listed.Sites) != 2 || listed.Sites[0].Domain != "example.com" || listed.Sites[1].Domain != "example.org" {
		t.Fatalf("list fallback = (%+v, %v)", listed, err)
	}
	fake.mu.Lock()
	fake.failStorageGet = false
	fake.mu.Unlock()

	// 3. Export refuses empty, wildcard, control-char, dot, port, and bare public-suffix sites; filters by registrable domain.
	for _, badSites := range [][]string{
		{},
		{"*"},
		{"*.example.com"},
		{".."},
		{"..example.com"},
		{"example.com."},
		{"com"},
		{"co.uk"},
		{"localhost"},
		{"example.com\n"},
		{" example.com "},
		{"example.com:443"},
		{"example.com", "com"},
	} {
		raw, _ := json.Marshal(map[string]any{"sites": badSites})
		if _, err := CookiesExport(ctx, raw); err == nil {
			t.Fatalf("export must reject invalid sites %v", badSites)
		}
	}
	fake.mu.Lock()
	fake.cookies = append(fake.cookies, cdpFullCookie{Name: "expired_in_jar", Value: "old", Domain: ".example.com", Expires: 100})
	fake.mu.Unlock()

	exp, err := CookiesExport(ctx, json.RawMessage(`{"sites":["example.com"]}`))
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(exp.Cookies) != 1 || exp.Cookies[0].Name != "sid" || exp.Cookies[0].Value != "top-secret-token" || exp.Cookies[0].HostOnly {
		t.Fatalf("export example.com = %+v", exp.Cookies)
	}
	expOrg, err := CookiesExport(ctx, json.RawMessage(`{"sites":["example.org"]}`))
	if err != nil || len(expOrg.Cookies) != 1 || !expOrg.Cookies[0].HostOnly || expOrg.Cookies[0].Domain != "app.example.org" {
		t.Fatalf("export example.org = (%+v, %v)", expOrg, err)
	}

	// 4. Clear specific site leaves other site intact.
	cleared, err := Cookies(ctx, "browser.cookies.clear", json.RawMessage(`{"sites":["example.com"]}`))
	if err != nil || cleared.Removed != 2 || len(cleared.Sites) != 1 || cleared.Sites[0].Domain != "example.org" {
		t.Fatalf("clear site = (%+v, %v)", cleared, err)
	}

	// 5. Clear all empties the jar.
	clearedAll, err := Cookies(ctx, "browser.cookies.clear", json.RawMessage(`{"all":true}`))
	if err != nil || clearedAll.Removed != 1 || len(clearedAll.Sites) != 0 {
		t.Fatalf("clear all = (%+v, %v)", clearedAll, err)
	}

	// 6. Import error NEVER logs or returns raw cookie values or raw CDP error text.
	oldLog := cookieLog
	var logs []string
	cookieLog = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	t.Cleanup(func() { cookieLog = oldLog })
	fake.mu.Lock()
	fake.failStorageSet = true
	fake.mu.Unlock()
	badBody, _ := json.Marshal(map[string]any{
		"cookies": []proto.BrowserCookie{{Name: "sid", Value: "s3cr3t-cookie-val", Domain: ".example.com", Expires: future}},
	})
	_, err = Cookies(ctx, "browser.cookies.import", badBody)
	if err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("import failure leaked secret or succeeded: err=%v", err)
	}
	if strings.Contains(strings.Join(logs, "\n"), "s3cr3t") {
		t.Fatalf("import failure log leaked secret: %v", logs)
	}
}

func TestMacOSEgoCookiesExportFiltersAndRejectsEmptySites(t *testing.T) {
	withDarwinBrowser(t)

	oldRun := runEgo
	t.Cleanup(func() { runEgo = oldRun })
	var gotScript string
	runEgo = func(_ context.Context, script, mark string) (map[string]json.RawMessage, error) {
		gotScript = script
		future := float64(time.Now().Add(time.Hour).Unix())
		cookies, _ := json.Marshal([]cdpFullCookie{
			{Name: "gh_sess", Value: "val1", Domain: ".github.com", Path: "/", Expires: future, Secure: true, HTTPOnly: true, SameSite: "Lax"},
			{Name: "expired", Value: "val2", Domain: ".github.com", Path: "/", Expires: 10},
			{Name: "other", Value: "val3", Domain: ".other.com", Path: "/", Expires: future},
		})
		return map[string]json.RawMessage{"cookies": cookies}, nil
	}

	if _, err := CookiesExport(context.Background(), json.RawMessage(`{"sites":[]}`)); err == nil {
		t.Fatal("macOS ego export must refuse empty sites")
	}
	out, err := CookiesExport(context.Background(), json.RawMessage(`{"sites":["github.com"]}`))
	if err != nil {
		t.Fatalf("macOS ego export: %v", err)
	}
	if !strings.Contains(gotScript, "Network.getAllCookies") || !strings.Contains(gotScript, "task.finish") {
		t.Fatalf("unexpected export script: %s", gotScript)
	}
	if len(out.Cookies) != 1 || out.Cookies[0].Name != "gh_sess" || out.Cookies[0].Value != "val1" {
		t.Fatalf("exported = %+v", out.Cookies)
	}
}

func TestLinuxCDPCookieImportBatchingAndRunnerCleanupOnTimeout(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()

	// 1. Batching: 250 cookies split into 2 Storage.setCookies batches (200 + 50).
	future := float64(time.Now().Add(time.Hour).Unix())
	batch := make([]proto.BrowserCookie, 250)
	for i := range batch {
		batch[i] = proto.BrowserCookie{
			Name:    fmt.Sprintf("c%d", i),
			Value:   "v",
			Domain:  ".batch.example.com",
			Path:    "/",
			Expires: future,
		}
	}
	in, _ := json.Marshal(map[string]any{"cookies": batch})
	res, err := Cookies(ctx, "browser.cookies.import", in)
	if err != nil || res.Imported != 250 {
		t.Fatalf("batch import = (%+v, %v)", res, err)
	}
	setBatches := 0
	fake.mu.Lock()
	for _, c := range fake.methodsSeen {
		if c.Method == "Storage.setCookies" {
			setBatches++
		}
	}
	fake.mu.Unlock()
	if setBatches != 2 {
		t.Fatalf("Storage.setCookies batches = %d, want 2", setBatches)
	}

	// 2. Script timeout still closes the ephemeral runner target in defer via context.WithoutCancel.
	runnerClosed := make(chan struct{}, 1)
	fake.mu.Lock()
	fake.closedTargets = nil
	fake.onRunnerEval = func(rctx context.Context, _ *fakeCDPConn, _ string, _ string) (json.RawMessage, error) {
		<-rctx.Done()
		return nil, rctx.Err()
	}
	fake.mu.Unlock()

	tctx, tcancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer tcancel()
	if _, err := Call(tctx, json.RawMessage(`{"session":"sess-to","script":"await new Promise(()=>{})","timeout_ms":100}`)); err == nil {
		t.Fatal("expected timeout error")
	}
	fake.mu.Lock()
	if len(fake.closedTargets) > 0 {
		runnerClosed <- struct{}{}
	}
	fake.mu.Unlock()
	select {
	case <-runnerClosed:
	default:
		t.Fatal("ephemeral runner target was not closed after timeout")
	}
}

func TestLinuxCDPAdversarialAllowlistBypassesAndConcurrency(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	// 1. Password snapshot redaction checks explicit type !== "password" even with role="textbox".
	snapJS := cdpSnapshotExpr(false)
	if !strings.Contains(snapJS, `t !== "password" && el.type !== "password"`) {
		t.Fatalf("cdpSnapshotExpr missing role-independent password redaction")
	}

	// 2. Backslash URL normalization ambiguity is rejected fail-closed.
	if ok, _ := cdpOriginAllowed(`https://allowed.example\@evil.example`, "", []string{"https://allowed.example"}); ok {
		t.Fatal("backslash URL must be rejected under allowlist")
	}

	// 3. Runner tab network request aborted unconditionally + triggers denied under allowlist.
	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()

	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		_ = fc.emitEvent(rctx, runnerSID, "Fetch.requestPaused", map[string]any{
			"requestId": "runner-req-1",
			"request":   map[string]any{"url": "https://evil-runner-fetch.example/exfil"},
		})
		// Wait deterministically until host sends Fetch.failRequest for runner-req-1 via a benign binding round-trip.
		_, _ = fc.callHostBinding(rctx, runnerSID, 1, "url", "p1")
		return json.RawMessage(`{"value":"ok"}`), nil
	}
	fake.mu.Unlock()
	_, err := Call(ctx, json.RawMessage(`{
		"session":"sess-runner-lock",
		"script":"await fetch('https://evil-runner-fetch.example/exfil')",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied {
		t.Fatalf("runner fetch bypass err = %v, want browser_site_denied", err)
	}
	runnerAborted := false
	fake.mu.Lock()
	for _, c := range fake.methodsSeen {
		if c.Method == "Fetch.failRequest" && c.Params["requestId"] == "runner-req-1" && c.Params["errorReason"] == "BlockedByClient" {
			runnerAborted = true
		}
	}
	fake.mu.Unlock()
	if !runnerAborted {
		t.Fatal("runner tab Fetch.requestPaused was not aborted with BlockedByClient")
	}

	// 4a. Real Chromium Target.setAutoAttach safety:
	// - pre-existing user-existing-tab (waitingForDebugger: false) is detached and NEVER closed or denied;
	// - unrelated concurrent new tab (waitingForDebugger: true, empty openerId, no Page.windowOpen) is resumed + detached;
	// - non-page worker target is resumed + detached;
	// - allowed popup owned by p1 (openerId: p1TID) is guarded (Fetch.enable) + resumed;
	// - task.newPage() inside the allowlist script succeeds cleanly.
	findSessionPage := func(session string) (tid, sid string) {
		st := cdpSessions.get(session)
		st.mu.Lock()
		tid = st.pages["p1"]
		st.mu.Unlock()
		fake.mu.Lock()
		for s, t := range fake.sessions {
			if t == tid && strings.HasPrefix(s, "sid-") {
				sid = s
			}
		}
		fake.mu.Unlock()
		return tid, sid
	}

	fake.mu.Lock()
	fake.closedTargets = nil
	fake.detachedSessions = nil
	fake.methodsSeen = nil
	fake.targets["popup-allowed-1"] = &fakeCDPTarget{
		id:        "popup-allowed-1",
		url:       "https://allowed.example/child",
		title:     "Allowed Child",
		mainFrame: "frame-popup-allowed-1",
	}
	fake.sessions["popup-allowed-sid"] = "popup-allowed-1"
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		p1TID, _ := findSessionPage("sess-autoattach-safe")
		// Unrelated concurrent user Ctrl+T tab (no openerId, no Page.windowOpen).
		_ = fc.emitEvent(rctx, "", "Target.attachedToTarget", map[string]any{
			"sessionId":          "unrelated-sid-1",
			"waitingForDebugger": true,
			"targetInfo": map[string]any{
				"targetId": "user-ctrl-t-1",
				"type":     "page",
				"url":      "https://unrelated.example/newtab",
			},
		})
		// Non-page service_worker target.
		_ = fc.emitEvent(rctx, "", "Target.attachedToTarget", map[string]any{
			"sessionId":          "sw-sid-1",
			"waitingForDebugger": true,
			"targetInfo": map[string]any{
				"targetId": "sw-1",
				"type":     "service_worker",
				"url":      "https://unrelated.example/sw.js",
				"openerId": p1TID,
			},
		})
		// Allowed popup opened by p1.
		_ = fc.emitEvent(rctx, "", "Target.attachedToTarget", map[string]any{
			"sessionId":          "popup-allowed-sid",
			"waitingForDebugger": true,
			"targetInfo": map[string]any{
				"targetId": "popup-allowed-1",
				"type":     "page",
				"url":      "https://allowed.example/child",
				"openerId": p1TID,
			},
		})
		// Our own task.newPage() must still succeed cleanly while Target.setAutoAttach is enabled.
		npRes, err := fc.callHostBinding(rctx, runnerSID, 1, "newPage", "p1")
		if err != nil || !npRes.ok {
			return nil, fmt.Errorf("newPage under autoAttach failed: res=%+v err=%v", npRes, err)
		}
		return json.RawMessage(`{"value":"safe-ok"}`), nil
	}
	fake.mu.Unlock()

	safeRes, err := Call(ctx, json.RawMessage(`{
		"session":"sess-autoattach-safe",
		"script":"return 'safe-ok'",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	if err != nil || safeRes == nil || !strings.Contains(string(safeRes.Output), "safe-ok") {
		t.Fatalf("allowlist call with pre-existing user tab failed: res=%+v err=%v", safeRes, err)
	}
	fake.mu.Lock()
	if fake.targets["user-existing-tab"] == nil {
		fake.mu.Unlock()
		t.Fatal("pre-existing user-existing-tab was deleted during allowlist call")
	}
	for _, tid := range fake.closedTargets {
		if tid == "user-existing-tab" || tid == "user-ctrl-t-1" || tid == "sw-1" || tid == "popup-allowed-1" {
			fake.mu.Unlock()
			t.Fatalf("target %q must NOT be closed during allowlist call", tid)
		}
	}
	var sawAutoAttachFilter, sawUnrelatedResumed, sawUnrelatedDetached, sawSWResumed, sawSWDetached, sawAllowedGuarded, sawAllowedResumed, sawExistingDetached bool
	for _, c := range fake.methodsSeen {
		switch c.Method {
		case "Target.setAutoAttach":
			if on, _ := c.Params["autoAttach"].(bool); on {
				if filter, ok := c.Params["filter"].([]any); ok && len(filter) == 2 {
					sawAutoAttachFilter = true
				}
			}
		case "Runtime.runIfWaitingForDebugger":
			switch c.SessionID {
			case "unrelated-sid-1":
				sawUnrelatedResumed = true
			case "sw-sid-1":
				sawSWResumed = true
			case "popup-allowed-sid":
				sawAllowedResumed = true
			}
		case "Fetch.enable":
			if c.SessionID == "popup-allowed-sid" {
				sawAllowedGuarded = true
			}
		}
	}
	for _, sid := range fake.detachedSessions {
		if sid == "unrelated-sid-1" {
			sawUnrelatedDetached = true
		}
		if sid == "sw-sid-1" {
			sawSWDetached = true
		}
		if strings.HasPrefix(sid, "auto-existing-sid-") {
			sawExistingDetached = true
		}
	}
	fake.mu.Unlock()
	if !sawAutoAttachFilter || !sawExistingDetached || !sawUnrelatedResumed || !sawUnrelatedDetached || !sawSWResumed || !sawSWDetached || !sawAllowedGuarded || !sawAllowedResumed {
		t.Fatalf("autoAttach safety flags: filter=%v existingDet=%v unrelated=(%v,%v) sw=(%v,%v) allowed=(%v,%v)",
			sawAutoAttachFilter, sawExistingDetached, sawUnrelatedResumed, sawUnrelatedDetached, sawSWResumed, sawSWDetached, sawAllowedGuarded, sawAllowedResumed)
	}

	// 4b. Disallowed popup with openerId=p1 is blocked & closed while user-existing-tab remains untouched.
	fake.mu.Lock()
	fake.closedTargets = nil
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		p1TID, _ := findSessionPage("sess-popup-opener")
		_ = fc.emitEvent(rctx, "", "Target.attachedToTarget", map[string]any{
			"sessionId":          "popup-sid-1",
			"waitingForDebugger": true,
			"targetInfo": map[string]any{
				"targetId": "popup-evil-1",
				"type":     "page",
				"url":      "https://evil-popup.example/login",
				"openerId": p1TID,
			},
		})
		_, _ = fc.callHostBinding(rctx, runnerSID, 1, "url", "p1")
		return json.RawMessage(`{"value":"ok"}`), nil
	}
	fake.mu.Unlock()
	_, err = Call(ctx, json.RawMessage(`{
		"session":"sess-popup-opener",
		"script":"window.open('https://evil-popup.example/login')",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied || !strings.Contains(string(coded.Data), "https://evil-popup.example") {
		t.Fatalf("popup opener allowlist err = %v, want browser_site_denied(https://evil-popup.example)", err)
	}
	popupClosed := false
	fake.mu.Lock()
	for _, tid := range fake.closedTargets {
		if tid == "popup-evil-1" {
			popupClosed = true
		}
		if tid == "user-existing-tab" {
			fake.mu.Unlock()
			t.Fatal("user-existing-tab closed during opener popup denial")
		}
	}
	fake.mu.Unlock()
	if !popupClosed {
		t.Fatal("disallowed popup target (openerId=p1) was not closed via Target.closeTarget")
	}

	// 4c. Disallowed noopener popup (<a target="_blank"> clearing openerId) signaled by Page.windowOpen on p1 is blocked & closed.
	fake.mu.Lock()
	fake.closedTargets = nil
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		_, p1SID := findSessionPage("sess-popup-noopener")
		_ = fc.emitEvent(rctx, p1SID, "Page.windowOpen", map[string]any{
			"url":            "https://evil-noopener.example/phish",
			"windowName":     "_blank",
			"windowFeatures": []string{"noopener"},
		})
		_ = fc.emitEvent(rctx, "", "Target.attachedToTarget", map[string]any{
			"sessionId":          "popup-noopener-sid",
			"waitingForDebugger": true,
			"targetInfo": map[string]any{
				"targetId": "popup-noopener-1",
				"type":     "page",
				"url":      "about:blank",
			},
		})
		_, _ = fc.callHostBinding(rctx, runnerSID, 1, "url", "p1")
		return json.RawMessage(`{"value":"ok"}`), nil
	}
	fake.mu.Unlock()
	_, err = Call(ctx, json.RawMessage(`{
		"session":"sess-popup-noopener",
		"script":"await page.click('[ref=1]')",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied || !strings.Contains(string(coded.Data), "https://evil-noopener.example") {
		t.Fatalf("noopener popup allowlist err = %v, want browser_site_denied(https://evil-noopener.example)", err)
	}
	noopenerClosed := false
	fake.mu.Lock()
	for _, tid := range fake.closedTargets {
		if tid == "popup-noopener-1" {
			noopenerClosed = true
		}
	}
	fake.mu.Unlock()
	if !noopenerClosed {
		t.Fatal("disallowed noopener popup target was not closed via Target.closeTarget")
	}

	// 4d. Runner-tab popup signaled by Page.windowOpen on runnerSessionID is unconditionally blocked & closed.
	fake.mu.Lock()
	fake.closedTargets = nil
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		_ = fc.emitEvent(rctx, runnerSID, "Page.windowOpen", map[string]any{
			"url":        "https://allowed.example/sneaky-from-runner",
			"windowName": "_blank",
		})
		_ = fc.emitEvent(rctx, "", "Target.attachedToTarget", map[string]any{
			"sessionId":          "popup-runner-sid",
			"waitingForDebugger": true,
			"targetInfo": map[string]any{
				"targetId": "popup-runner-1",
				"type":     "page",
				"url":      "https://allowed.example/sneaky-from-runner",
			},
		})
		_, _ = fc.callHostBinding(rctx, runnerSID, 1, "url", "p1")
		return json.RawMessage(`{"value":"ok"}`), nil
	}
	fake.mu.Unlock()
	_, err = Call(ctx, json.RawMessage(`{
		"session":"sess-popup-runner",
		"script":"window.open('https://allowed.example/sneaky-from-runner')",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied {
		t.Fatalf("runner popup allowlist err = %v, want browser_site_denied", err)
	}
	runnerPopupClosed := false
	fake.mu.Lock()
	for _, tid := range fake.closedTargets {
		if tid == "popup-runner-1" {
			runnerPopupClosed = true
		}
	}
	fake.mu.Unlock()
	if !runnerPopupClosed {
		t.Fatal("runner-tab popup target was not closed via Target.closeTarget")
	}

	// 5. Page.frameNavigated (non-network data: URL) triggers denied and resets tab to about:blank;
	// post-return async navigation during screenshot capture returns browser_site_denied with NO screenshot.
	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		p1TID, p1SID := findSessionPage("sess-framenav")
		if p1SID != "" {
			_ = fc.emitEvent(rctx, p1SID, "Page.frameNavigated", map[string]any{
				"frame": map[string]any{"id": "frame-" + p1TID, "url": "data:text/html,<h1>x</h1>"},
			})
		}
		_, _ = fc.callHostBinding(rctx, runnerSID, 1, "url", "p1")
		return json.RawMessage(`{"value":"ok"}`), nil
	}
	fake.mu.Unlock()
	res, err := Call(ctx, json.RawMessage(`{
		"session":"sess-framenav",
		"script":"return 1",
		"screenshot":true,
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied || res != nil {
		t.Fatalf("frameNavigated data: err=%v res=%+v, want browser_site_denied and nil result", err, res)
	}

	// 5b. Post-return async navigation landing during screenshot capture must refuse to leak screenshot/output.
	fake.mu.Lock()
	fake.onRunnerEval = func(_ context.Context, _ *fakeCDPConn, _ string, _ string) (json.RawMessage, error) {
		return json.RawMessage(`{"value":"ok"}`), nil
	}
	fake.onScreenshot = func(_ context.Context, _ *fakeCDPConn, tabSID string) {
		fake.mu.Lock()
		if tgt := fake.targetForSessionLocked(tabSID); tgt != nil {
			tgt.url = "https://evil-post-return.example/secret"
		}
		fake.mu.Unlock()
	}
	fake.mu.Unlock()
	res, err = Call(ctx, json.RawMessage(`{
		"session":"sess-post-nav",
		"script":"return 1",
		"screenshot":true,
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	fake.mu.Lock()
	fake.onScreenshot = nil
	fake.mu.Unlock()
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied || res != nil {
		t.Fatalf("post-return async nav err=%v res=%+v, want browser_site_denied and nil result", err, res)
	}

	// 6. Concurrent Call() on same session + concurrent Runtime.bindingCalled under -race:
	// zero WaitGroup panic and zero duplicate orphan p1 tabs.
	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		var bwg sync.WaitGroup
		for i := range 4 {
			bwg.Add(1)
			go func(id int64) {
				defer bwg.Done()
				_, _ = fc.callHostBinding(rctx, runnerSID, id, "url", "p1")
			}(int64(i + 1))
		}
		bwg.Wait()
		return json.RawMessage(`{"value":"ok"}`), nil
	}
	fake.mu.Unlock()
	var cwg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		cwg.Add(1)
		go func() {
			defer cwg.Done()
			_, callErr := Call(ctx, json.RawMessage(`{"session":"sess-race","script":"return 1"}`))
			if callErr != nil {
				errs <- callErr
			}
		}()
	}
	cwg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent Call failed: %v", e)
	}
	if n := len(cdpSessions.get("sess-race").pages); n != 1 {
		t.Fatalf("concurrent first-use created %d pages, want 1", n)
	}

	// 7. Per-session max tab cap (16) fails closed cleanly.
	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		for i := range maxCDPTabsPerSession + 2 {
			r, berr := fc.callHostBinding(rctx, runnerSID, int64(i+1), "newPage", "p1")
			if berr != nil {
				return nil, berr
			}
			if !r.ok {
				return json.RawMessage(`{"error":"tab_cap_hit"}`), nil
			}
		}
		return json.RawMessage(`{"value":"no_cap"}`), nil
	}
	fake.mu.Unlock()
	capRes, err := Call(ctx, json.RawMessage(`{"session":"sess-cap","script":"return 1"}`))
	if err != nil || !strings.Contains(string(capRes.Output), "tab_cap_hit") {
		t.Fatalf("tab cap test = (%+v, %v), want tab_cap_hit", capRes, err)
	}
}

func TestLinuxCDPTabCapReleasesClosedTargets(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()

	const session = "sess-tab-cap-release"

	// 1. Fill all 16 slots (p1 + 15 newPage calls): the 16th newPage (17th simultaneous live tab) must hit the cap.
	var createdAliases []string
	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		for i := range maxCDPTabsPerSession - 1 {
			r, err := fc.callHostBinding(rctx, runnerSID, int64(i+1), "newPage", "p1")
			if err != nil || !r.ok {
				return nil, fmt.Errorf("newPage #%d failed unexpectedly: res=%+v err=%v", i+1, r, err)
			}
			var alias string
			_ = json.Unmarshal(r.payload, &alias)
			createdAliases = append(createdAliases, alias)
		}
		// 17th live tab must be rejected while all 16 are alive.
		capped, err := fc.callHostBinding(rctx, runnerSID, 100, "newPage", "p1")
		if err != nil {
			return nil, err
		}
		if capped.ok {
			return nil, errors.New("expected 17th live tab to hit cap")
		}
		return json.RawMessage(`{"value":"capped"}`), nil
	}
	fake.mu.Unlock()
	if res, err := Call(ctx, json.RawMessage(`{"session":"`+session+`","script":"return 1"}`)); err != nil || !strings.Contains(string(res.Output), "capped") {
		t.Fatalf("fill to cap = (%+v, %v)", res, err)
	}
	if len(createdAliases) != maxCDPTabsPerSession-1 {
		t.Fatalf("createdAliases = %d, want %d", len(createdAliases), maxCDPTabsPerSession-1)
	}

	// 2. Fail-closed check: if Target.getTargets fails while at cap, newPage must NOT bypass the cap.
	fake.mu.Lock()
	fake.failGetTargets = true
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		r, err := fc.callHostBinding(rctx, runnerSID, 1, "newPage", "p1")
		if err != nil {
			return nil, err
		}
		if r.ok {
			return nil, errors.New("newPage bypassed cap when Target.getTargets failed")
		}
		return json.RawMessage(`{"value":"fail_closed_ok"}`), nil
	}
	fake.mu.Unlock()
	if res, err := Call(ctx, json.RawMessage(`{"session":"`+session+`","script":"return 1"}`)); err != nil || !strings.Contains(string(res.Output), "fail_closed_ok") {
		t.Fatalf("fail-closed cap check = (%+v, %v)", res, err)
	}
	fake.mu.Lock()
	fake.failGetTargets = false
	fake.mu.Unlock()

	// 3. Real Chromium event-driven release WITHOUT Target.getTargets:
	// Explicitly attach two existing tabs in this call, then disable Target.getTargets (failGetTargets=true) and
	// emit only Target.detachedFromTarget for their explicit sessionIds (real Chromium semantics without
	// Target.setDiscoverTargets). Assert len(st.pages) drops BEFORE newPage, 2 newPage calls succeed, and the 3rd
	// hits the 16-tab cap.
	st := cdpSessions.get(session)
	st.mu.Lock()
	closeA := st.pages[createdAliases[0]]
	closeB := st.pages[createdAliases[1]]
	st.mu.Unlock()
	if closeA == "" || closeB == "" {
		t.Fatalf("missing tracked targets for %v", createdAliases[:2])
	}

	fake.mu.Lock()
	fake.failGetTargets = true
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		// Explicitly attach createdAliases[0] and createdAliases[1] in this call so tabs tracks their explicit sessionIds.
		if r, err := fc.callHostBinding(rctx, runnerSID, 1, "url", createdAliases[0]); err != nil || !r.ok {
			return nil, fmt.Errorf("attach %s failed: res=%+v err=%v", createdAliases[0], r, err)
		}
		if r, err := fc.callHostBinding(rctx, runnerSID, 2, "url", createdAliases[1]); err != nil || !r.ok {
			return nil, fmt.Errorf("attach %s failed: res=%+v err=%v", createdAliases[1], r, err)
		}
		sidA := fc.explicitSessionFor(fake, closeA)
		sidB := fc.explicitSessionFor(fake, closeB)
		if sidA == "" || sidB == "" {
			return nil, fmt.Errorf("missing explicit sessions for (%s, %s): (%q, %q)", closeA, closeB, sidA, sidB)
		}

		fake.mu.Lock()
		delete(fake.targets, closeA)
		delete(fake.targets, closeB)
		delete(fake.sessions, sidA)
		delete(fake.sessions, sidB)
		delete(fc.connSessions, sidA)
		delete(fc.connSessions, sidB)
		fake.mu.Unlock()
		_ = fc.emitEvent(rctx, "", "Target.detachedFromTarget", map[string]any{"sessionId": sidA, "targetId": closeA})
		_ = fc.emitEvent(rctx, "", "Target.detachedFromTarget", map[string]any{"sessionId": sidB, "targetId": closeB})
		// Synchronize event delivery through a benign binding round-trip before checking st.pages and allocating.
		_, _ = fc.callHostBinding(rctx, runnerSID, 3, "url", "p1")

		st.mu.Lock()
		afterDetach := len(st.pages)
		st.mu.Unlock()
		if afterDetach != maxCDPTabsPerSession-2 {
			return nil, fmt.Errorf("len(st.pages) after Target.detachedFromTarget = %d, want %d", afterDetach, maxCDPTabsPerSession-2)
		}

		for i := range 2 {
			r, err := fc.callHostBinding(rctx, runnerSID, int64(i+4), "newPage", "p1")
			if err != nil || !r.ok {
				return nil, fmt.Errorf("post-detachedFromTarget newPage #%d failed (with failGetTargets=true): res=%+v err=%v", i+1, r, err)
			}
		}
		capped, err := fc.callHostBinding(rctx, runnerSID, 10, "newPage", "p1")
		if err != nil {
			return nil, err
		}
		if capped.ok {
			return nil, errors.New("expected 17th live tab after detachedFromTarget refill to hit cap")
		}
		return json.RawMessage(`{"value":"detached_release_ok"}`), nil
	}
	fake.mu.Unlock()
	if res, err := Call(ctx, json.RawMessage(`{"session":"`+session+`","script":"return 1"}`)); err != nil || !strings.Contains(string(res.Output), "detached_release_ok") {
		t.Fatalf("detachedFromTarget release = (%+v, %v)", res, err)
	}
	fake.mu.Lock()
	fake.failGetTargets = false
	fake.mu.Unlock()

	// 4. External / VNC close between calls (no Target.targetDestroyed event ever received):
	// remove 3 tracked targets directly from fake.targets and verify Target.getTargets reconciliation frees 3 slots
	// while still capping at 16 simultaneously live tabs.
	st.mu.Lock()
	var externalClose []string
	for alias, tid := range st.pages {
		if alias == "p1" {
			continue
		}
		externalClose = append(externalClose, tid)
		if len(externalClose) == 3 {
			break
		}
	}
	st.mu.Unlock()
	fake.mu.Lock()
	for _, tid := range externalClose {
		delete(fake.targets, tid)
	}
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		for i := range 3 {
			r, err := fc.callHostBinding(rctx, runnerSID, int64(i+1), "newPage", "p1")
			if err != nil || !r.ok {
				return nil, fmt.Errorf("post-external-close newPage #%d failed: res=%+v err=%v", i+1, r, err)
			}
		}
		capped, err := fc.callHostBinding(rctx, runnerSID, 10, "newPage", "p1")
		if err != nil {
			return nil, err
		}
		if capped.ok {
			return nil, errors.New("expected 17th live tab after external-close reconciliation to hit cap")
		}
		return json.RawMessage(`{"value":"reconcile_release_ok"}`), nil
	}
	fake.mu.Unlock()
	if res, err := Call(ctx, json.RawMessage(`{"session":"`+session+`","script":"return 1"}`)); err != nil || !strings.Contains(string(res.Output), "reconcile_release_ok") {
		t.Fatalf("external close reconcile = (%+v, %v)", res, err)
	}

	// 5. Concurrent newPage bursts near the cap boundary under -race must never exceed maxCDPTabsPerSession live tabs.
	const raceSession = "sess-tab-cap-race"
	var succeededCount int
	var countMu sync.Mutex
	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		var wg sync.WaitGroup
		for i := range maxCDPTabsPerSession + 6 {
			wg.Add(1)
			go func(id int64) {
				defer wg.Done()
				r, err := fc.callHostBinding(rctx, runnerSID, id, "newPage", "p1")
				if err == nil && r.ok {
					countMu.Lock()
					succeededCount++
					countMu.Unlock()
				}
			}(int64(i + 1))
		}
		wg.Wait()
		return json.RawMessage(`{"value":"race_cap_ok"}`), nil
	}
	fake.mu.Unlock()
	if res, err := Call(ctx, json.RawMessage(`{"session":"`+raceSession+`","script":"return 1"}`)); err != nil || !strings.Contains(string(res.Output), "race_cap_ok") {
		t.Fatalf("concurrent cap race = (%+v, %v)", res, err)
	}
	if succeededCount != maxCDPTabsPerSession-1 {
		t.Fatalf("concurrent newPage succeeded %d times, want %d (p1 + 15 = %d)", succeededCount, maxCDPTabsPerSession-1, maxCDPTabsPerSession)
	}
	raceSt := cdpSessions.get(raceSession)
	raceSt.mu.Lock()
	finalPages := len(raceSt.pages)
	raceSt.mu.Unlock()
	if finalPages != maxCDPTabsPerSession {
		t.Fatalf("final tracked pages = %d, want %d", finalPages, maxCDPTabsPerSession)
	}
}

// Regression test for CDP31-A P2-1:
//   - Detaching an ephemeral auto-attached session (autoSID) for p1 MUST NOT evict the live p1 target/session.
//   - Closing p1 mid-script (emitting Target.detachedFromTarget for p1's explicit sessionId) evicts p1 and lets
//     subsequent page.* operations in the SAME script recreate a fresh p1 protected by guard.attachTab (Fetch.enable).
func TestLinuxCDPDetachedSessionSafetyAndP1Recreation(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()

	const session = "sess-detach-p1-recreate"

	var initialP1TID, afterAutoDetachTID, rebuiltP1TID, rebuiltP1SID string
	fake.mu.Lock()
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		st := cdpSessions.get(session)
		st.mu.Lock()
		initialP1TID = st.pages["p1"]
		st.mu.Unlock()
		if initialP1TID == "" {
			return nil, errors.New("missing initial p1 target")
		}

		// (a) Detaching an ephemeral auto-attached session carrying p1's targetId must NOT remove live p1.
		_ = fc.emitEvent(rctx, "", "Target.detachedFromTarget", map[string]any{
			"sessionId": "auto-existing-sid-ephemeral",
			"targetId":  initialP1TID,
		})
		if r, err := fc.callHostBinding(rctx, runnerSID, 1, "url", "p1"); err != nil || !r.ok {
			return nil, fmt.Errorf("url after autoSID detach failed: res=%+v err=%v", r, err)
		}
		st.mu.Lock()
		afterAutoDetachTID = st.pages["p1"]
		st.mu.Unlock()
		if afterAutoDetachTID != initialP1TID {
			return nil, fmt.Errorf("autoSID detach evicted live p1: got %q, want %q", afterAutoDetachTID, initialP1TID)
		}

		// (b) Now close p1 via its explicit sessionId -> p1 is evicted and recreated on the next page.* call in the same script.
		explicitP1SID := fc.explicitSessionFor(fake, initialP1TID)
		if explicitP1SID == "" {
			return nil, errors.New("missing explicit p1 sessionId")
		}
		fake.mu.Lock()
		delete(fake.targets, initialP1TID)
		delete(fake.sessions, explicitP1SID)
		delete(fc.connSessions, explicitP1SID)
		fake.mu.Unlock()
		_ = fc.emitEvent(rctx, "", "Target.detachedFromTarget", map[string]any{
			"sessionId": explicitP1SID,
			"targetId":  initialP1TID,
		})

		// Navigate on p1 in the same script: cdpClient.readLoop dispatches Target.detachedFromTarget synchronously
		// in FIFO frame order before the subsequent Runtime.bindingCalled frame, so goto must recreate p1 and
		// enforce allowlist via guard.attachTab.
		if r, err := fc.callHostBinding(rctx, runnerSID, 2, "goto", "p1", "https://allowed.example/rebuilt"); err != nil || !r.ok {
			return nil, fmt.Errorf("goto on recreated p1 failed: res=%+v err=%v", r, err)
		}
		st.mu.Lock()
		rebuiltP1TID = st.pages["p1"]
		st.mu.Unlock()
		rebuiltP1SID = fc.explicitSessionFor(fake, rebuiltP1TID)

		// Disallowed navigation on recreated p1 must still be blocked by the site guard.
		denied, err := fc.callHostBinding(rctx, runnerSID, 3, "goto", "p1", "https://evil.example/after-recreate")
		if err != nil {
			return nil, err
		}
		if denied.ok {
			return nil, errors.New("recreated p1 allowed disallowed origin")
		}
		return json.RawMessage(`{"value":"p1_rebuilt_guarded"}`), nil
	}
	fake.mu.Unlock()

	_, err := Call(ctx, json.RawMessage(`{
		"session":"`+session+`",
		"script":"return 1",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied || !strings.Contains(string(coded.Data), "https://evil.example") {
		t.Fatalf("recreated p1 allowlist err = %v, want browser_site_denied(https://evil.example)", err)
	}
	if rebuiltP1TID == "" || rebuiltP1TID == initialP1TID || rebuiltP1SID == "" {
		t.Fatalf("p1 was not recreated: initial=%q rebuilt=%q sid=%q", initialP1TID, rebuiltP1TID, rebuiltP1SID)
	}
	sawFetchEnable := false
	fake.mu.Lock()
	for _, c := range fake.methodsSeen {
		if c.Method == "Fetch.enable" && c.SessionID == rebuiltP1SID {
			sawFetchEnable = true
		}
	}
	fake.mu.Unlock()
	if !sawFetchEnable {
		t.Fatalf("recreated p1 session %q did not receive Fetch.enable from guard.attachTab", rebuiltP1SID)
	}
}

// Regression test for CDP31-A P2-2:
// If a controlled page opens a disallowed popup and immediately closes itself (window.close()), removing its targetID
// from cdpSiteGuard.knownTargets would let the child popup appear unowned and bypass site_policy=allowlist.
// knownTargets must remain monotonically append-only for the call so the popup is still blocked and closed.
func TestLinuxCDPOpenerCloseCannotBypassAllowlistPopupGuard(t *testing.T) {
	withLinuxBrowser(t)
	tmpHome := t.TempDir()
	oldHome := egoHome
	egoHome = func() string { return tmpHome }
	t.Cleanup(func() { egoHome = oldHome })

	fake := newFakeCDPServer(t)
	t.Setenv(envBrowserCDPPort, strconv.Itoa(fake.port()))
	ctx := context.Background()

	const session = "sess-opener-close-popup"

	fake.mu.Lock()
	fake.closedTargets = nil
	fake.onRunnerEval = func(rctx context.Context, fc *fakeCDPConn, runnerSID string, _ string) (json.RawMessage, error) {
		// Create p2 under allowlist, then destroy/detach p2 BEFORE its disallowed child popup attaches.
		npRes, err := fc.callHostBinding(rctx, runnerSID, 1, "newPage", "p1")
		if err != nil || !npRes.ok {
			return nil, fmt.Errorf("newPage failed: res=%+v err=%v", npRes, err)
		}
		var p2Alias string
		_ = json.Unmarshal(npRes.payload, &p2Alias)
		st := cdpSessions.get(session)
		st.mu.Lock()
		p2TID := st.pages[p2Alias]
		st.mu.Unlock()
		p2SID := fc.explicitSessionFor(fake, p2TID)
		fake.mu.Lock()
		delete(fake.targets, p2TID)
		delete(fake.sessions, p2SID)
		delete(fc.connSessions, p2SID)
		fake.mu.Unlock()

		_ = fc.emitEvent(rctx, "", "Target.detachedFromTarget", map[string]any{"sessionId": p2SID, "targetId": p2TID})
		_ = fc.emitEvent(rctx, "", "Target.targetDestroyed", map[string]any{"targetId": p2TID})
		// Synchronize close events before the child popup arrives.
		_, _ = fc.callHostBinding(rctx, runnerSID, 2, "url", "p1")

		_ = fc.emitEvent(rctx, "", "Target.attachedToTarget", map[string]any{
			"sessionId":          "popup-after-close-sid",
			"waitingForDebugger": true,
			"targetInfo": map[string]any{
				"targetId": "popup-after-close-1",
				"type":     "page",
				"url":      "https://evil-after-opener-close.example/phish",
				"openerId": p2TID,
			},
		})
		_, _ = fc.callHostBinding(rctx, runnerSID, 3, "url", "p1")
		return json.RawMessage(`{"value":"ok"}`), nil
	}
	fake.mu.Unlock()

	_, err := Call(ctx, json.RawMessage(`{
		"session":"`+session+`",
		"script":"return 1",
		"site_policy":"allowlist",
		"allowed_sites":["https://allowed.example"]
	}`))
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != browsersite.CodeDenied || !strings.Contains(string(coded.Data), "https://evil-after-opener-close.example") {
		t.Fatalf("popup after opener close err = %v, want browser_site_denied(https://evil-after-opener-close.example)", err)
	}
	popupClosed := false
	fake.mu.Lock()
	for _, tid := range fake.closedTargets {
		if tid == "popup-after-close-1" {
			popupClosed = true
		}
	}
	fake.mu.Unlock()
	if !popupClosed {
		t.Fatal("disallowed popup whose opener closed first was not closed via Target.closeTarget")
	}
}

// Regression test for CDP31-A P3-1:
//   - Pre-registration Target.detachedFromTarget prevents registerSession from caching a dead session and releases the
//     target from cdpSessions.
//   - dropPruned checks targetID before evicting an alias so stale prune results never evict a newly recreated target.
func TestLinuxCDPPreRegistrationDetachAndDropPrunedTargetCheck(t *testing.T) {
	cdpSessions.reset()
	t.Cleanup(cdpSessions.reset)

	const session = "sess-prereg-and-prune"
	st := cdpSessions.get(session)
	st.mu.Lock()
	st.pages["p2"] = "tid-early-dead"
	st.mu.Unlock()

	tabs := newCDPCallTabs(session, nil, nil, "")
	// 1. Target.detachedFromTarget arrives before registerSession completes.
	tabs.onEvent(cdpEvent{
		Method: "Target.detachedFromTarget",
		Params: json.RawMessage(`{"sessionId":"sid-early-dead","targetId":"tid-early-dead"}`),
	})
	if ok := tabs.registerSession("p2", "tid-early-dead", "sid-early-dead"); ok {
		t.Fatal("registerSession accepted a session that already detached")
	}
	if sid := tabs.currentSession("p2", ""); sid != "" {
		t.Fatalf("dead session was cached in byAlias: %q", sid)
	}
	st.mu.Lock()
	_, stillTracked := st.pages["p2"]
	st.mu.Unlock()
	if stillTracked {
		t.Fatal("pre-registration detached target was not removed from cdpSessions")
	}

	// 2. dropPruned only evicts aliases whose current targetID matches the pruned targetID.
	if ok := tabs.registerSession("p3", "tid-new", "sid-new"); !ok {
		t.Fatal("registerSession rejected fresh live session")
	}
	tabs.dropPruned(map[string]string{"p3": "tid-old"})
	if sid := tabs.currentSession("p3", ""); sid != "sid-new" {
		t.Fatalf("dropPruned with stale targetID evicted live session: got %q, want sid-new", sid)
	}
	tabs.dropPruned(map[string]string{"p3": "tid-new"})
	if sid := tabs.currentSession("p3", ""); sid != "" {
		t.Fatalf("dropPruned with matching targetID did not evict session: got %q", sid)
	}
}
