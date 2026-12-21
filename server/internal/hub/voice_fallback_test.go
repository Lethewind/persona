package hub

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/extwire"
)

// configurableVoiceBackend is a fake voice extension unix-socket server whose behavior can be switched at runtime
// (healthy, 503 unavailable, 400 bad request, or hung before sending headers) to test standby fallback and recovery.
type configurableVoiceBackend struct {
	origin string
	mu     sync.Mutex
	mode   string // "" (healthy), "503", "hang", "400"
	paths  []string
	calls  map[string]bool // the avatar call tokens whose video socket (/avatar/ws?call=) this voice serves
}

func startConfigurableVoiceSocket(t *testing.T, sockPath, origin string) *configurableVoiceBackend {
	t.Helper()
	fb := &configurableVoiceBackend{origin: origin}
	mux := http.NewServeMux()
	handle := func(w http.ResponseWriter, r *http.Request, okFn func()) {
		fb.mu.Lock()
		fb.paths = append(fb.paths, r.Method+" "+r.URL.Path)
		mode := fb.mode
		fb.mu.Unlock()
		switch mode {
		case "503":
			writeCode(w, http.StatusServiceUnavailable, "no_upstream", "voice upstream unavailable", nil)
			return
		case "400":
			writeCode(w, http.StatusBadRequest, "bad_request", "invalid voice request", nil)
			return
		case "hang":
			<-r.Context().Done()
			return
		}
		okFn()
	}
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "origin": origin})
	})
	mux.HandleFunc("GET /info", func(w http.ResponseWriter, r *http.Request) {
		handle(w, r, func() {
			writeJSON(w, map[string]any{
				"protocol": 2,
				"features": []string{"target", "runs", "asks", "speak", "dictation"},
				"origin":   origin,
				"device":   r.Header.Get(extwire.HeaderDevice),
			})
		})
	})
	mux.HandleFunc("GET /models", func(w http.ResponseWriter, r *http.Request) {
		handle(w, r, func() {
			writeJSON(w, map[string]any{
				"models":  []map[string]any{{"id": "live/live-1", "name": "Live 1"}},
				"default": "live/live-1",
				"origin":  origin,
			})
		})
	})
	mux.HandleFunc("GET /voices", func(w http.ResponseWriter, r *http.Request) {
		handle(w, r, func() {
			writeJSON(w, map[string]any{
				"voices":  []map[string]any{{"id": "alloy", "name": "Alloy"}},
				"default": "alloy",
				"origin":  origin,
			})
		})
	})
	mux.HandleFunc("POST /speak", func(w http.ResponseWriter, r *http.Request) {
		handle(w, r, func() {
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"text"`) {
				writeCode(w, http.StatusBadRequest, "bad_request", "missing text", nil)
				return
			}
			w.Header().Set("Content-Type", "audio/pcm")
			w.Header().Set("X-Persona-Audio-Rate", "16000")
			w.Header().Set("X-Voice-Origin", origin)
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			chunk := bytes.Repeat([]byte{0x11, 0x22}, 8192)
			rc := http.NewResponseController(w)
			for range 40 {
				if _, err := w.Write(chunk); err != nil {
					return
				}
				_ = rc.Flush()
			}
		})
	})
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		handle(w, r, func() {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			c.SetReadLimit(16 << 20)
			ctx := r.Context()
			typ, raw, err := c.Read(ctx)
			if err != nil || typ != websocket.MessageText {
				return
			}
			var start struct {
				Type string `json:"type"`
				Mode string `json:"mode"`
			}
			if json.Unmarshal(raw, &start) != nil || start.Type != "start" {
				return
			}
			ready, _ := json.Marshal(map[string]any{
				"type":     "ready",
				"protocol": 2,
				"mode":     start.Mode,
				"origin":   origin,
				"device":   r.Header.Get(extwire.HeaderDevice),
			})
			if err := c.Write(ctx, websocket.MessageText, ready); err != nil {
				return
			}
			var upBytes atomic.Int64
			for {
				mt, data, err := c.Read(ctx)
				if err != nil {
					return
				}
				if mt == websocket.MessageBinary {
					upBytes.Add(int64(len(data)))
					continue
				}
				var msg struct {
					Text string `json:"text"`
				}
				if json.Unmarshal(data, &msg) == nil && msg.Text == "stats" {
					stat, _ := json.Marshal(map[string]any{"type": "stats", "up_bytes": upBytes.Load(), "origin": origin})
					if err := c.Write(ctx, websocket.MessageText, stat); err != nil {
						return
					}
				}
			}
		})
	})
	// GET /avatar/ws?call=<token>: a call's avatar video socket, as the voice extension serves it (avatar_stage.go): a
	// call this voice does not serve is 404 avatar_not_found; one it serves upgrades and sends a binary frame naming
	// the origin.
	mux.HandleFunc("GET /avatar/ws", func(w http.ResponseWriter, r *http.Request) {
		handle(w, r, func() {
			fb.mu.Lock()
			known := fb.calls[r.URL.Query().Get("call")]
			fb.mu.Unlock()
			if !known {
				writeCode(w, http.StatusNotFound, "avatar_not_found", "no call with that avatar token", nil)
				return
			}
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			ctx := r.Context()
			if err := c.Write(ctx, websocket.MessageBinary, []byte("video from "+origin)); err != nil {
				return
			}
			for {
				if _, _, err := c.Read(ctx); err != nil {
					return
				}
			}
		})
	})

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })
	return fb
}

func (fb *configurableVoiceBackend) setMode(mode string) {
	fb.mu.Lock()
	fb.mode = mode
	fb.mu.Unlock()
}

// serveCall makes this voice serve the call whose avatar token is call, as if the call's /ws had started here.
func (fb *configurableVoiceBackend) serveCall(call string) {
	fb.mu.Lock()
	if fb.calls == nil {
		fb.calls = map[string]bool{}
	}
	fb.calls[call] = true
	fb.mu.Unlock()
}

func (fb *configurableVoiceBackend) reset() {
	fb.mu.Lock()
	fb.paths = nil
	fb.mu.Unlock()
}

func (fb *configurableVoiceBackend) nonHealthPaths() []string {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	var out []string
	for _, p := range fb.paths {
		if p != "GET /health" {
			out = append(out, p)
		}
	}
	return out
}

func hasRunningVoiceExtension(body []byte, key string) bool {
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return false
	}
	var items []struct {
		ID     string `json:"id"`
		Kind   string `json:"kind"`
		Status string `json:"status"`
	}
	if json.Unmarshal(top[key], &items) != nil {
		return false
	}
	for _, item := range items {
		if item.ID == "voice" && item.Kind == "voice" && item.Status == "running" {
			return true
		}
	}
	return false
}

func TestHasRunningVoiceExtension(t *testing.T) {
	tests := []struct {
		name string
		key  string
		body string
		want bool
	}{
		{
			name: "other_extension_running_while_voice_starting",
			key:  "extensions",
			body: `{"extensions":[{"id":"cache-monitor","kind":"ui","status":"running"},{"id":"voice","kind":"voice","status":"starting"}]}`,
			want: false,
		},
		{
			name: "voice_running_in_extensions",
			key:  "extensions",
			body: `{"extensions":[{"id":"cache-monitor","kind":"ui","status":"running"},{"id":"voice","kind":"voice","status":"running"}]}`,
			want: true,
		},
		{
			name: "wrong_kind",
			key:  "extensions",
			body: `{"extensions":[{"id":"voice","kind":"other","status":"running"}]}`,
			want: false,
		},
		{
			name: "legacy_plugins_key",
			key:  "plugins",
			body: `{"plugins":[{"id":"voice","kind":"voice","status":"running"}]}`,
			want: true,
		},
		{
			name: "mismatched_key",
			key:  "extensions",
			body: `{"plugins":[{"id":"voice","kind":"voice","status":"running"}]}`,
			want: false,
		},
		{
			name: "invalid_json",
			key:  "extensions",
			body: `{not-json`,
			want: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasRunningVoiceExtension([]byte(tc.body), tc.key); got != tc.want {
				t.Fatalf("hasRunningVoiceExtension(%s, %q) = %v, want %v", tc.body, tc.key, got, tc.want)
			}
		})
	}
}

func waitLocalVoiceReady(t *testing.T, hub *voiceMeshHub, token string) {
	t.Helper()
	eventually(t, 15*time.Second, hub.h.hubName()+" local voice extension running", func() bool {
		st, b := hub.do(t, http.MethodGet, "/api/v1/extensions", token, "")
		return st == http.StatusOK && hasRunningVoiceExtension(b, "extensions")
	})
}

func startPublicMemberServer(t *testing.T, member *voiceMeshHub) *httptest.Server {
	t.Helper()
	memberPub := httptest.NewUnstartedServer(idleBodies(member.h.routes()))
	memberPub.EnableHTTP2 = true
	memberPub.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, publicProxyKey{}, true)
	}
	memberPub.StartTLS()
	t.Cleanup(memberPub.Close)
	return memberPub
}

func voiceTestClients(t *testing.T) (h2, h1 *http.Client) {
	t.Helper()
	h2 = &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
			ForceAttemptHTTP2: true,
		},
	}
	h1 = &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
			ForceAttemptHTTP2: false,
		},
	}
	t.Cleanup(h2.CloseIdleConnections)
	t.Cleanup(h1.CloseIdleConnections)
	return h2, h1
}

func assertVoiceEndpointsOrigin(t *testing.T, baseURL, token, wantOrigin string, h2, h1 *http.Client, extraHeaders map[string]string, wsQuery string) {
	t.Helper()
	for _, tc := range []struct {
		name, path string
	}{
		{"info", "/api/v1/extensions/voice/info"},
		{"legacy_info", "/api/v1/plugins/voice/info"},
		{"models", "/api/v1/extensions/voice/models"},
		{"voices", "/api/v1/extensions/voice/voices?model=live/live-1"},
	} {
		req, _ := http.NewRequest(http.MethodGet, baseURL+tc.path, nil)
		req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Accept-Encoding": {"gzip"}}
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		resp, err := h2.Do(req)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		b := readVoiceTestBody(t, resp)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status = %d, want 200: %s", tc.name, resp.StatusCode, b)
			continue
		}
		if want := `"origin":"` + wantOrigin + `"`; !strings.Contains(string(b), want) {
			t.Errorf("%s: body %s missing %s", tc.name, b, want)
		}
	}

	// POST /speak: verify body is intact and full 640 KiB PCM stream arrives from wantOrigin.
	req, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/extensions/voice/speak", strings.NewReader(`{"text":"hello standby"}`))
	req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := h2.Do(req)
	if err != nil {
		t.Errorf("speak: %v", err)
	} else {
		pcm, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Errorf("speak read: %v", err)
		} else if resp.StatusCode != http.StatusOK {
			t.Errorf("speak status = %d, want 200: %s", resp.StatusCode, pcm)
		} else {
			if got := resp.Header.Get("X-Voice-Origin"); got != wantOrigin {
				t.Errorf("speak X-Voice-Origin = %q, want %q", got, wantOrigin)
			}
			if rate := resp.Header.Get("X-Persona-Audio-Rate"); rate != "16000" {
				t.Errorf("speak X-Persona-Audio-Rate = %q, want 16000", rate)
			}
			if len(pcm) != 40*16384 {
				t.Errorf("speak PCM bytes = %d, want %d", len(pcm), 40*16384)
			}
		}
	}

	// WS /ws (ordinary + dictation): upgrades and routes to wantOrigin.
	for _, mode := range []string{"", "dictation"} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		wsURL := "wss" + strings.TrimPrefix(baseURL, "https") + "/api/v1/extensions/voice/ws" + wsQuery
		hdr := http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		for k, v := range extraHeaders {
			hdr.Set(k, v)
		}
		conn, wsResp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			HTTPClient: h1,
			HTTPHeader: hdr,
		})
		if err != nil {
			cancel()
			status := 0
			if wsResp != nil {
				status = wsResp.StatusCode
			}
			t.Errorf("ws (mode=%q): dial failed (status=%d): %v", mode, status, err)
			continue
		}
		startPayload := `{"type":"start","protocol":2}`
		if mode != "" {
			startPayload = `{"type":"start","protocol":2,"mode":"` + mode + `"}`
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(startPayload)); err != nil {
			conn.CloseNow()
			cancel()
			t.Fatalf("ws (mode=%q) write start: %v", mode, err)
		}
		_, raw, err := conn.Read(ctx)
		if err != nil {
			conn.CloseNow()
			cancel()
			t.Fatalf("ws (mode=%q) read ready: %v", mode, err)
		}
		if want := `"origin":"` + wantOrigin + `"`; !strings.Contains(string(raw), want) {
			conn.CloseNow()
			cancel()
			t.Fatalf("ws (mode=%q) ready = %s, want %s", mode, raw, want)
		}
		if mode == "" {
			// Verify binary audio + stats frame over the upgraded connection.
			chunk := bytes.Repeat([]byte{0x07, 0x08}, 4096)
			if err := conn.Write(ctx, websocket.MessageBinary, chunk); err != nil {
				conn.CloseNow()
				cancel()
				t.Fatalf("ws binary write: %v", err)
			}
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"text","text":"stats"}`)); err != nil {
				conn.CloseNow()
				cancel()
				t.Fatalf("ws stats write: %v", err)
			}
			_, statRaw, err := conn.Read(ctx)
			if err != nil {
				conn.CloseNow()
				cancel()
				t.Fatalf("ws stats read: %v", err)
			}
			if !strings.Contains(string(statRaw), `"up_bytes":8192`) {
				conn.CloseNow()
				cancel()
				t.Fatalf("ws stats = %s, want up_bytes 8192", statRaw)
			}
		}
		conn.CloseNow()
		cancel()
	}
}

// TestMemberVoiceFallbackWhenCenterUnreachable verifies that when a standby member hub cannot reach the primary
// center hub, direct client requests on voice routes (/extensions discovery, /info, /models, /voices, /speak, /ws)
// fall back to the member hub's local voice extension while non-voice routes still answer 503 center_unreachable and
// auth restrictions are enforced (Refs #21994).
func TestMemberVoiceFallbackWhenCenterUnreachable(t *testing.T) {
	sockDir := shortTempDir(t)
	centerSock := filepath.Join(sockDir, "center-voice.sock")
	memberSock := filepath.Join(sockDir, "member-voice.sock")
	centerVoice := startConfigurableVoiceSocket(t, centerSock, "center")
	memberVoice := startConfigurableVoiceSocket(t, memberSock, "member")

	center := startVoiceMeshHub(t, hubB, "Center", nil, nil, centerSock)
	member := startVoiceMeshHub(t, hubA, "Member", nil, nil, memberSock)
	memberPub := startPublicMemberServer(t, member)
	h2, h1 := voiceTestClients(t)

	memberTok, _ := member.deviceToken(t, roleFull)
	memberAnswerTok, _ := member.deviceToken(t, roleAnswer)
	waitLocalVoiceReady(t, member, memberTok)

	joinHubs(t, member.testHub, center.testHub)
	member.waitCenter(t, hubB)
	center.waitCenter(t, hubB)

	centerTok, _ := center.deviceToken(t, roleFull)

	eventually(t, 15*time.Second, "voice reachable through member via center", func() bool {
		st, b := member.do(t, http.MethodGet, "/api/v1/extensions/voice/info", memberTok, "")
		return st == http.StatusOK && strings.Contains(string(b), `"origin":"center"`)
	})
	// Prime centerTok through member once while center is reachable (as a live client would).
	if st, b := member.do(t, http.MethodGet, "/api/v1/extensions/voice/info", centerTok, ""); st != http.StatusOK || !strings.Contains(string(b), `"origin":"center"`) {
		t.Fatalf("centerTok via member before outage = %d %s", st, b)
	}
	if got := memberVoice.nonHealthPaths(); len(got) != 0 {
		t.Fatalf("member local voice hit while center healthy: %v", got)
	}
	if len(centerVoice.nonHealthPaths()) == 0 {
		t.Fatal("center voice received no traffic before outage")
	}

	// Stop the primary center hub; member remains in standby (isMember() == true).
	center.stop()
	eventually(t, 15*time.Second, "member sees center unreachable", func() bool {
		return !member.h.centerReachable()
	})
	if !member.h.isMember() {
		t.Fatal("member unexpectedly promoted itself to center")
	}
	memberVoice.reset()

	// Non-voice routes must still report 503 center_unreachable.
	if st, b := member.do(t, http.MethodGet, "/api/v1/machines", memberTok, ""); st != http.StatusServiceUnavailable || !strings.Contains(string(b), "center_unreachable") {
		t.Fatalf("GET /api/v1/machines during center outage = %d %s, want 503 center_unreachable", st, b)
	}

	// Voice discovery returns the member's local running voice extension.
	for _, tc := range []struct {
		path, key string
	}{
		{"/api/v1/extensions", "extensions"},
		{"/api/v1/plugins", "plugins"},
	} {
		req, _ := http.NewRequest(http.MethodGet, memberPub.URL+tc.path, nil)
		req.Header = http.Header{"Authorization": {"Bearer " + memberTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := h2.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		b := readVoiceTestBody(t, resp)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !hasRunningVoiceExtension(b, tc.key) {
			t.Errorf("GET %s during outage = %d %s, want 200 with running voice", tc.path, resp.StatusCode, b)
		}
	}

	// All voice endpoints fall back to the member's local voice extension for both memberTok and verified centerTok.
	assertVoiceEndpointsOrigin(t, memberPub.URL, memberTok, "member", h2, h1, nil, "")
	assertVoiceEndpointsOrigin(t, memberPub.URL, centerTok, "member", h2, h1, nil, "")

	// Auth and security boundaries must hold during fallback.
	t.Run("auth_boundaries_during_outage", func(t *testing.T) {
		// Member's answer-only device is refused with 403.
		req, _ := http.NewRequest(http.MethodGet, memberPub.URL+"/api/v1/extensions/voice/info", nil)
		req.Header = http.Header{"Authorization": {"Bearer " + memberAnswerTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("answer-only token during outage = %d, want 403", resp.StatusCode)
		}

		// Member's master token over sourcePublic is refused with 403 master_token_local_only.
		req, _ = http.NewRequest(http.MethodGet, memberPub.URL+"/api/v1/extensions/voice/info", nil)
		req.Header.Set("Authorization", "Bearer "+member.h.cfg.Token)
		resp, err = h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b := readVoiceTestBody(t, resp)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "master_token_local_only") {
			t.Fatalf("member master token over public source = %d %s, want 403 master_token_local_only", resp.StatusCode, b)
		}

		// Unknown / uncached token must not get 200 and must not get false 401 (preserves 503 center_unreachable).
		req, _ = http.NewRequest(http.MethodGet, memberPub.URL+"/api/v1/extensions/voice/info", nil)
		req.Header.Set("Authorization", "Bearer jd_unknown_center_token")
		resp, err = h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b = readVoiceTestBody(t, resp)
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(b), "center_unreachable") {
			t.Fatalf("unknown token during outage = %d %s, want 503 center_unreachable", resp.StatusCode, b)
		}

		// Missing token must be refused with 401.
		req, _ = http.NewRequest(http.MethodGet, memberPub.URL+"/api/v1/extensions/voice/info", nil)
		resp, err = h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("missing token during outage = %d, want 401", resp.StatusCode)
		}
	})
}

// TestMemberVoiceFallbackWhenCenterVoiceUnavailable verifies standby local fallback when the primary center hub is
// reachable but its voice extension is missing (404), returning 503, or timing out, and verifies immediate return
// to the primary center once its voice recovers (Refs #21994).
func TestMemberVoiceFallbackWhenCenterVoiceUnavailable(t *testing.T) {
	t.Run("center_voice_missing_404", func(t *testing.T) {
		sockDir := shortTempDir(t)
		memberSock := filepath.Join(sockDir, "member-voice.sock")
		startConfigurableVoiceSocket(t, memberSock, "member")

		// Center has no voice extension at all; member has local voice.
		center := startVoiceMeshHub(t, hubB, "Center", nil, nil, "")
		member := startVoiceMeshHub(t, hubA, "Member", nil, nil, memberSock)
		memberPub := startPublicMemberServer(t, member)
		h2, h1 := voiceTestClients(t)

		memberTok, _ := member.deviceToken(t, roleFull)
		waitLocalVoiceReady(t, member, memberTok)
		joinHubs(t, member.testHub, center.testHub)
		member.waitCenter(t, hubB)
		center.waitCenter(t, hubB)

		centerTok, centerID := center.deviceToken(t, roleFull)
		centerAnswerTok, _ := center.deviceToken(t, roleAnswer)

		eventually(t, 15*time.Second, "member sees center reachable", func() bool {
			return member.h.centerReachable()
		})
		eventually(t, 15*time.Second, "member token handed over to center", func() bool {
			st, _ := center.do(t, http.MethodGet, "/api/v1/machines", memberTok, "")
			return st == http.StatusOK
		})

		// Discovery via member supplements the missing voice extension with member's local running voice.
		req, _ := http.NewRequest(http.MethodGet, memberPub.URL+"/api/v1/extensions", nil)
		req.Header = http.Header{"Authorization": {"Bearer " + centerTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b := readVoiceTestBody(t, resp)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !hasRunningVoiceExtension(b, "extensions") {
			t.Errorf("GET /api/v1/extensions = %d %s, want running local voice supplemented", resp.StatusCode, b)
		}

		signed, _, err := center.h.signURLForPrincipal(principal{ID: centerID, Role: roleFull, registeredDevice: true},
			requestClient{Platform: "web", ClientProtocol: 2, MinHubProtocol: 1}, "/api/v1/extensions/voice/info", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		req, _ = http.NewRequest(http.MethodGet, memberPub.URL+signed, nil)
		req.Header.Set("X-Persona-Min-Hub-Protocol", "99")
		resp, err = h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != signedNoStoreHeader {
			t.Fatalf("signed voice fallback: %d, %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
		}

		// Both memberTok and never-before-seen centerTok fall back to member's local voice.
		assertVoiceEndpointsOrigin(t, memberPub.URL, memberTok, "member", h2, h1, nil, "")
		assertVoiceEndpointsOrigin(t, memberPub.URL, centerTok, "member", h2, h1, nil, "")

		// Cached center-only manager selector falls back cleanly to member's local default voice.
		assertVoiceEndpointsOrigin(t, memberPub.URL, memberTok, "member", h2, h1, map[string]string{ManagerHeader: "center-only-mgr"}, "?manager=center-only-mgr")

		// Auth failures on center must never fall back.
		for _, tc := range []struct {
			name, tok string
			want      int
		}{
			{"answer_only", centerAnswerTok, http.StatusForbidden},
			{"bad_token", "jd_invalid", http.StatusUnauthorized},
			{"center_master_public", center.h.cfg.Token, http.StatusForbidden},
		} {
			req, _ := http.NewRequest(http.MethodGet, memberPub.URL+"/api/v1/extensions/voice/info", nil)
			req.Header = http.Header{"Authorization": {"Bearer " + tc.tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
			resp, err := h2.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("%s: status = %d, want %d", tc.name, resp.StatusCode, tc.want)
			}
		}

		// A missing non-voice extension must stay 404 (must not alias to local voice).
		req, _ = http.NewRequest(http.MethodGet, memberPub.URL+"/api/v1/extensions/not-voice/info", nil)
		req.Header = http.Header{"Authorization": {"Bearer " + memberTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err = h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("unknown extension /info = %d, want 404", resp.StatusCode)
		}
	})

	t.Run("center_voice_503_and_recovery", func(t *testing.T) {
		sockDir := shortTempDir(t)
		centerSock := filepath.Join(sockDir, "center-voice.sock")
		memberSock := filepath.Join(sockDir, "member-voice.sock")
		centerVoice := startConfigurableVoiceSocket(t, centerSock, "center")
		memberVoice := startConfigurableVoiceSocket(t, memberSock, "member")

		center := startVoiceMeshHub(t, hubB, "Center", nil, nil, centerSock)
		member := startVoiceMeshHub(t, hubA, "Member", nil, nil, memberSock)
		memberPub := startPublicMemberServer(t, member)
		h2, h1 := voiceTestClients(t)

		memberTok, _ := member.deviceToken(t, roleFull)
		waitLocalVoiceReady(t, member, memberTok)
		joinHubs(t, member.testHub, center.testHub)
		member.waitCenter(t, hubB)
		center.waitCenter(t, hubB)

		eventually(t, 15*time.Second, "voice reachable on center via member", func() bool {
			st, b := member.do(t, http.MethodGet, "/api/v1/extensions/voice/info", memberTok, "")
			return st == http.StatusOK && strings.Contains(string(b), `"origin":"center"`)
		})

		// Center voice returns 503 -> all voice routes fall back to member's local voice.
		centerVoice.setMode("503")
		assertVoiceEndpointsOrigin(t, memberPub.URL, memberTok, "member", h2, h1, nil, "")

		// Client 400 error from center must NOT trigger fallback.
		centerVoice.setMode("400")
		memberVoice.reset()
		req, _ := http.NewRequest(http.MethodPost, memberPub.URL+"/api/v1/extensions/voice/speak", strings.NewReader(`{"text":"hi"}`))
		req.Header = http.Header{"Authorization": {"Bearer " + memberTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("center 400 status = %d, want 400", resp.StatusCode)
		}
		if got := memberVoice.nonHealthPaths(); len(got) != 0 {
			t.Fatalf("center 400 triggered local fallback: %v", got)
		}

		// Once center voice recovers, traffic goes back to center with zero local hits.
		centerVoice.setMode("")
		memberVoice.reset()
		assertVoiceEndpointsOrigin(t, memberPub.URL, memberTok, "center", h2, h1, nil, "")
		if got := memberVoice.nonHealthPaths(); len(got) != 0 {
			t.Fatalf("member local voice hit after center recovery: %v", got)
		}
	})

	t.Run("center_voice_timeout_falls_back_without_breaking_established_ws", func(t *testing.T) {
		sockDir := shortTempDir(t)
		centerSock := filepath.Join(sockDir, "center-voice.sock")
		memberSock := filepath.Join(sockDir, "member-voice.sock")
		centerVoice := startConfigurableVoiceSocket(t, centerSock, "center")
		startConfigurableVoiceSocket(t, memberSock, "member")

		center := startVoiceMeshHub(t, hubB, "Center", nil, nil, centerSock)
		member := startVoiceMeshHub(t, hubA, "Member", nil, nil, memberSock)
		memberPub := startPublicMemberServer(t, member)
		h2, h1 := voiceTestClients(t)

		memberTok, _ := member.deviceToken(t, roleFull)
		waitLocalVoiceReady(t, member, memberTok)
		joinHubs(t, member.testHub, center.testHub)
		member.waitCenter(t, hubB)
		center.waitCenter(t, hubB)

		eventually(t, 15*time.Second, "voice reachable on center via member", func() bool {
			st, b := member.do(t, http.MethodGet, "/api/v1/extensions/voice/info", memberTok, "")
			return st == http.StatusOK && strings.Contains(string(b), `"origin":"center"`)
		})

		// Shorten timeouts for the test so hung center headers trigger local fallback quickly.
		oldDial, oldHdr, oldSpeak := voiceForwardDialTimeout, voiceForwardHeaderTimeout, voiceSpeakHeaderTimeout
		voiceForwardDialTimeout = 300 * time.Millisecond
		voiceForwardHeaderTimeout = 300 * time.Millisecond
		voiceSpeakHeaderTimeout = 300 * time.Millisecond
		t.Cleanup(func() {
			voiceForwardDialTimeout, voiceForwardHeaderTimeout, voiceSpeakHeaderTimeout = oldDial, oldHdr, oldSpeak
		})

		// First verify an established WS to center stays alive well past voiceForwardHeaderTimeout.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		wsURL := "wss" + strings.TrimPrefix(memberPub.URL, "https") + "/api/v1/extensions/voice/ws"
		conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
			HTTPClient: h1,
			HTTPHeader: http.Header{"Authorization": {"Bearer " + memberTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}},
		})
		if err != nil {
			cancel()
			t.Fatalf("dial established center ws: %v", err)
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"start","protocol":2}`)); err != nil {
			conn.CloseNow()
			cancel()
			t.Fatal(err)
		}
		_, raw, err := conn.Read(ctx)
		if err != nil || !strings.Contains(string(raw), `"origin":"center"`) {
			conn.CloseNow()
			cancel()
			t.Fatalf("established center ws ready = %s (err=%v)", raw, err)
		}
		timer := time.NewTimer(500 * time.Millisecond) // longer than 300ms header timeout
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			conn.CloseNow()
			cancel()
			t.Fatalf("context canceled waiting past header timeout: %v", ctx.Err())
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"text","text":"stats"}`)); err != nil {
			conn.CloseNow()
			cancel()
			t.Fatalf("established ws closed prematurely after header timeout: %v", err)
		}
		if _, statRaw, err := conn.Read(ctx); err != nil || !strings.Contains(string(statRaw), `"origin":"center"`) {
			conn.CloseNow()
			cancel()
			t.Fatalf("established ws stats after header timeout = %s (err=%v)", statRaw, err)
		}
		conn.CloseNow()
		cancel()

		// Now hang center's voice backend: all 5 routes must time out and fall back to member's local voice.
		centerVoice.setMode("hang")
		assertVoiceEndpointsOrigin(t, memberPub.URL, memberTok, "member", h2, h1, nil, "")
	})

	t.Run("member_without_local_voice_preserves_center_error", func(t *testing.T) {
		center := startVoiceMeshHub(t, hubB, "Center", nil, nil, "")
		member := startVoiceMeshHub(t, hubA, "Member", nil, nil, "")
		memberPub := startPublicMemberServer(t, member)
		h2, _ := voiceTestClients(t)

		memberTok, _ := member.deviceToken(t, roleFull)
		joinHubs(t, member.testHub, center.testHub)
		member.waitCenter(t, hubB)
		center.waitCenter(t, hubB)

		eventually(t, 15*time.Second, "member token handed over", func() bool {
			st, _ := center.do(t, http.MethodGet, "/api/v1/machines", memberTok, "")
			return st == http.StatusOK
		})

		// Center 404 preserved when member has no local voice.
		req, _ := http.NewRequest(http.MethodGet, memberPub.URL+"/api/v1/extensions/voice/info", nil)
		req.Header = http.Header{"Authorization": {"Bearer " + memberTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("no local voice + center 404 = %d, want 404", resp.StatusCode)
		}

		// Center unreachable 503 preserved when member has no local voice.
		center.stop()
		eventually(t, 15*time.Second, "member sees center unreachable", func() bool {
			return !member.h.centerReachable()
		})
		for _, path := range []string{"/api/v1/extensions", "/api/v1/extensions/voice/info"} {
			req, _ := http.NewRequest(http.MethodGet, memberPub.URL+path, nil)
			req.Header = http.Header{"Authorization": {"Bearer " + memberTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
			resp, err := h2.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b := readVoiceTestBody(t, resp)
			resp.Body.Close()
			if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(b), "center_unreachable") {
				t.Fatalf("no local voice + center down %s = %d %s, want 503 center_unreachable", path, resp.StatusCode, b)
			}
		}
	})

	t.Run("revoked_center_token_blocked_and_peer_auth_header_never_leaks", func(t *testing.T) {
		sockDir := shortTempDir(t)
		centerSock := filepath.Join(sockDir, "center-voice.sock")
		memberSock := filepath.Join(sockDir, "member-voice.sock")
		startConfigurableVoiceSocket(t, centerSock, "center")
		startConfigurableVoiceSocket(t, memberSock, "member")

		center := startVoiceMeshHub(t, hubB, "Center", nil, nil, centerSock)
		member := startVoiceMeshHub(t, hubA, "Member", nil, nil, memberSock)
		memberPub := startPublicMemberServer(t, member)
		h2, _ := voiceTestClients(t)

		waitLocalVoiceReady(t, member, member.h.cfg.Token)
		joinHubs(t, member.testHub, center.testHub)
		member.waitCenter(t, hubB)
		center.waitCenter(t, hubB)

		adminTok, _ := center.deviceToken(t, roleFull)
		centerTok, centerDevID := center.deviceToken(t, roleFull)

		// Verify normal forwarded response works and never leaks internal peer auth headers.
		req, _ := http.NewRequest(http.MethodGet, memberPub.URL+"/api/v1/extensions/voice/info", nil)
		req.Header = http.Header{"Authorization": {"Bearer " + centerTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("centerTok /info = %d, want 200", resp.StatusCode)
		}
		if got := resp.Header.Get(hdrPeerAuth); got != "" {
			t.Fatalf("internal header %s leaked to client: %q", hdrPeerAuth, got)
		}

		// Revoke centerTok on center and wait for revocation to propagate to member.
		if st, b := center.do(t, http.MethodDelete, "/api/v1/auth/tokens/"+centerDevID, adminTok, ""); st != http.StatusOK {
			t.Fatalf("revoke centerTok: %d %s", st, b)
		}
		eventually(t, 15*time.Second, "member records centerTok revocation", func() bool {
			return member.h.isPeerAuthRevoked(centerDevID)
		})

		// Stop center: revoked centerTok must NOT be accepted by local fallback.
		center.stop()
		eventually(t, 15*time.Second, "member sees center unreachable", func() bool {
			return !member.h.centerReachable()
		})
		req, _ = http.NewRequest(http.MethodGet, memberPub.URL+"/api/v1/extensions/voice/info", nil)
		req.Header = http.Header{"Authorization": {"Bearer " + centerTok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err = h2.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatalf("revoked centerTok unexpectedly succeeded during outage")
		}
	})

	t.Run("member_local_voice_hub_api_calls_reach_center_safely", func(t *testing.T) {
		box := newMeshNode("uid-box", "box", "s1")
		box.resident = true
		center := startVoiceMeshHub(t, hubB, "Center", []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}}, []*meshNode{box}, "")
		member := startVoiceMeshHub(t, hubA, "Member", nil, nil, "")

		joinHubs(t, member.testHub, center.testHub)
		member.waitCenter(t, hubB)
		center.waitCenter(t, hubB)

		centerTok, _ := center.deviceToken(t, roleFull)
		eventually(t, 15*time.Second, "box online on center", func() bool {
			return center.machines(t, centerTok)["box"].Online
		})

		// Member's local voice subprocess calls member's loopback HTTP URL with member.h.cfg.Token.
		// When center is online, session/machine lookups must succeed (instead of 401 from mismatched master tokens).
		req, _ := http.NewRequest(http.MethodGet, member.plain.URL+"/api/v1/machines", nil)
		req.Header = http.Header{"Authorization": {"Bearer " + member.h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b := readVoiceTestBody(t, resp)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), `"id":"box"`) {
			t.Fatalf("member loopback master token GET /api/v1/machines = %d %s, want 200 with center machine box", resp.StatusCode, b)
		}

		// Owner-only code installation on center must remain forbidden for forwarded member-local requests.
		req, _ = http.NewRequest(http.MethodPost, member.plain.URL+"/api/v1/extensions/-/preview", strings.NewReader(`{"source":"dir:/tmp"}`))
		req.Header = http.Header{"Authorization": {"Bearer " + member.h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		resp, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("member loopback master token POST /extensions/-/preview = %d, want 403", resp.StatusCode)
		}
	})
}

func TestIsVoiceExtensionPath(t *testing.T) {
	for _, tc := range []struct {
		path, id, leaf string
		ok             bool
	}{
		{"/api/v1/extensions/voice/info", "voice", "info", true},
		{"/api/v1/extensions/voice/ws", "voice", "ws", true},
		{"/api/v1/extensions/voice/avatar/ws", "voice", "avatar/ws", true},
		{"/api/v1/plugins/voice/avatar/ws", "voice", "avatar/ws", true},
		// The poster, other avatar paths and anything below the video socket are no call's voice route.
		{"/api/v1/extensions/voice/avatar/poster", "", "", false},
		{"/api/v1/extensions/voice/avatar", "", "", false},
		{"/api/v1/extensions/voice/avatar/ws/x", "", "", false},
		{"/api/v1/extensions/voice/avatar/", "", "", false},
		{"/api/v1/extensions/-/avatar/ws", "", "", false},
		{"/api/v1/extensions//avatar/ws", "", "", false},
		{"/api/v1/sessions/voice/avatar/ws", "", "", false},
	} {
		id, leaf, ok := isVoiceExtensionPath(tc.path)
		if id != tc.id || leaf != tc.leaf || ok != tc.ok {
			t.Errorf("isVoiceExtensionPath(%q) = %q, %q, %v, want %q, %q, %v", tc.path, id, leaf, ok, tc.id, tc.leaf, tc.ok)
		}
	}
}

// dialAvatarVideo opens the voice extension's avatar video socket of call through baseURL (a member's public
// address) and returns its first frame, or the status and body the upgrade was refused with.
func dialAvatarVideo(t *testing.T, h1 *http.Client, baseURL, token, call string) (frame string, status int, body string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	u := "wss" + strings.TrimPrefix(baseURL, "https") + "/api/v1/extensions/voice/avatar/ws?call=" + call
	conn, res, err := websocket.Dial(ctx, u, &websocket.DialOptions{
		HTTPClient: h1,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}},
	})
	if err != nil {
		if res == nil {
			t.Fatalf("avatar/ws: no answer: %v", err)
		}
		b, _ := io.ReadAll(res.Body)
		return "", res.StatusCode, string(b)
	}
	defer conn.CloseNow()
	typ, b, err := conn.Read(ctx)
	if err != nil || typ != websocket.MessageBinary {
		t.Fatalf("avatar/ws first frame: %v %q (err=%v)", typ, b, err)
	}
	return string(b), http.StatusSwitchingProtocols, ""
}

// TestMemberAvatarVideoFollowsTheCallsVoice verifies that a call's avatar video socket (avatar/ws?call=<token>) on a
// standby member goes where the call's voice is. A call the center's voice serves keeps its video on the center and
// the member's voice is never asked (as before). A call the member's local voice serves (the center's voice was
// unavailable when it began) gets its video from the member, both while the center is reachable (its voice answers
// 404 avatar_not_found for a call it does not know) and while the center is unreachable; before, both forwarded to
// the center only and the app got 404 or 503 for the video while the call's audio went on. A call neither voice
// serves keeps the center's answer.
func TestMemberAvatarVideoFollowsTheCallsVoice(t *testing.T) {
	const (
		centerCall = "c3a1f0e2d4b6a8c0e1f2a3b4c5d6e7f8"
		memberCall = "4d5e6f708192a3b4c5d6e7f8091a2b3c"
		noCall     = "0f1e2d3c4b5a69788796a5b4c3d2e1f0"
	)
	sockDir := shortTempDir(t)
	centerSock := filepath.Join(sockDir, "center-voice.sock")
	memberSock := filepath.Join(sockDir, "member-voice.sock")
	centerVoice := startConfigurableVoiceSocket(t, centerSock, "center")
	memberVoice := startConfigurableVoiceSocket(t, memberSock, "member")
	centerVoice.serveCall(centerCall)
	memberVoice.serveCall(memberCall)

	center := startVoiceMeshHub(t, hubB, "Center", nil, nil, centerSock)
	member := startVoiceMeshHub(t, hubA, "Member", nil, nil, memberSock)
	memberPub := startPublicMemberServer(t, member)
	_, h1 := voiceTestClients(t)

	memberTok, _ := member.deviceToken(t, roleFull)
	waitLocalVoiceReady(t, member, memberTok)
	joinHubs(t, member.testHub, center.testHub)
	member.waitCenter(t, hubB)
	center.waitCenter(t, hubB)
	eventually(t, 15*time.Second, "voice reachable on center via member", func() bool {
		st, b := member.do(t, http.MethodGet, "/api/v1/extensions/voice/info", memberTok, "")
		return st == http.StatusOK && strings.Contains(string(b), `"origin":"center"`)
	})
	if !member.h.isMember() {
		t.Fatal("member is not a standby member")
	}

	// The center's call: its video comes from the center, and the member's local voice is never asked.
	centerVoice.reset()
	memberVoice.reset()
	if frame, st, b := dialAvatarVideo(t, h1, memberPub.URL, memberTok, centerCall); frame != "video from center" {
		t.Fatalf("center's call: frame %q (status %d %s), want the center's video", frame, st, b)
	}
	if got := memberVoice.nonHealthPaths(); len(got) != 0 {
		t.Fatalf("center's call reached the member's local voice: %v", got)
	}
	if got := centerVoice.nonHealthPaths(); !slices.Contains(got, "GET /avatar/ws") {
		t.Fatalf("center's voice saw %v, want its avatar/ws", got)
	}

	// The member's call, center reachable: the center's voice does not know it (404), the member's local voice
	// serves its video.
	centerVoice.reset()
	memberVoice.reset()
	if frame, st, b := dialAvatarVideo(t, h1, memberPub.URL, memberTok, memberCall); frame != "video from member" {
		t.Fatalf("member's call, center reachable: frame %q (status %d %s), want the member's video", frame, st, b)
	}
	if got := centerVoice.nonHealthPaths(); !slices.Contains(got, "GET /avatar/ws") {
		t.Fatalf("center's voice saw %v, want the center asked first", got)
	}
	if got := memberVoice.nonHealthPaths(); !slices.Contains(got, "GET /avatar/ws") {
		t.Fatalf("member's voice saw %v, want its avatar/ws", got)
	}

	// A call neither voice serves keeps the center's 404.
	if frame, st, b := dialAvatarVideo(t, h1, memberPub.URL, memberTok, noCall); st != http.StatusNotFound || !strings.Contains(b, "avatar_not_found") {
		t.Fatalf("unknown call, center reachable: frame %q status %d %s, want the center's 404 avatar_not_found", frame, st, b)
	}

	// The center goes away; the member stays a standby member and its call's video stays with it.
	center.stop()
	eventually(t, 15*time.Second, "member sees center unreachable", func() bool {
		return !member.h.centerReachable()
	})
	if !member.h.isMember() {
		t.Fatal("member unexpectedly promoted itself to center")
	}
	memberVoice.reset()
	if frame, st, b := dialAvatarVideo(t, h1, memberPub.URL, memberTok, memberCall); frame != "video from member" {
		t.Fatalf("member's call, center unreachable: frame %q (status %d %s), want the member's video", frame, st, b)
	}
	if got := memberVoice.nonHealthPaths(); !slices.Contains(got, "GET /avatar/ws") {
		t.Fatalf("member's voice saw %v, want its avatar/ws", got)
	}

	// The center's call cannot be served by the member: the center's outage stays the answer.
	if frame, st, b := dialAvatarVideo(t, h1, memberPub.URL, memberTok, centerCall); st != http.StatusServiceUnavailable || !strings.Contains(b, "center_unreachable") {
		t.Fatalf("center's call, center unreachable: frame %q status %d %s, want 503 center_unreachable", frame, st, b)
	}

	// Non-voice routes still answer the center's outage.
	if st, b := member.do(t, http.MethodGet, "/api/v1/machines", memberTok, ""); st != http.StatusServiceUnavailable || !strings.Contains(string(b), "center_unreachable") {
		t.Fatalf("GET /api/v1/machines during center outage = %d %s, want 503 center_unreachable", st, b)
	}
}

func TestPeerLocalHeaderMustMatchAuthenticatedPeer(t *testing.T) {
	box := newMeshNode("uid-box", "box", "s1")
	box.resident = true
	center := startVoiceMeshHub(t, hubC, "Center", []MachineConfig{{ID: "box", Name: "Box", Kind: "ssh"}}, []*meshNode{box}, "")
	memberA := startVoiceMeshHub(t, hubA, "MemberA", nil, nil, "")
	memberB := startVoiceMeshHub(t, hubB, "MemberB", nil, nil, "")

	joinHubs(t, memberA.testHub, center.testHub)
	joinHubs(t, memberB.testHub, center.testHub)
	memberA.waitCenter(t, hubC)
	memberB.waitCenter(t, hubC)
	center.waitCenter(t, hubC)

	centerTok, _ := center.deviceToken(t, roleFull)
	eventually(t, 15*time.Second, "box online and both members registered under center", func() bool {
		recA := center.h.recordOf(hubA)
		recB := center.h.recordOf(hubB)
		return recA != nil && recA.Center == hubC &&
			recB != nil && recB.Center == hubC &&
			memberA.h.peerLinkTo(hubC) != nil &&
			center.machines(t, centerTok)["box"].Online
	})

	linkA := memberA.h.peerLinkTo(hubC)
	if linkA == nil || linkA.Transport == nil {
		t.Fatal("memberA has no peer transport to center")
	}
	peerClient := &http.Client{Transport: linkA.Transport}

	// Spoofed identity: memberA's authenticated peer link claims X-Persona-Peer-Local=hubB with no Authorization.
	// Center must reject this as unauthenticated (401), never granting roleFull.
	spoofReq, _ := http.NewRequest(http.MethodGet, "http://peer/api/v1/machines", nil)
	spoofReq.Header.Set(hdrPeerTTL, itoa(meshTTL))
	spoofReq.Header.Set(hdrPeerSource, "lan 127.0.0.1 plain")
	spoofReq.Header.Set(hdrPeerLocal, hubB)
	spoofResp, err := peerClient.Do(spoofReq)
	if err != nil {
		t.Fatal(err)
	}
	spoofBody := readVoiceTestBody(t, spoofResp)
	spoofResp.Body.Close()
	if spoofResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("memberA spoofing X-Persona-Peer-Local=%s without Authorization = %d %s, want 401", hubB, spoofResp.StatusCode, spoofBody)
	}

	// Matching identity over LAN source: memberA claiming its own hub ID continues to work.
	selfReq, _ := http.NewRequest(http.MethodGet, "http://peer/api/v1/machines", nil)
	selfReq.Header.Set(hdrPeerTTL, itoa(meshTTL))
	selfReq.Header.Set(hdrPeerSource, "lan 127.0.0.1 plain")
	selfReq.Header.Set(hdrPeerLocal, hubA)
	selfReq.Header.Set("X-Persona-Client-Protocol", "2")
	selfReq.Header.Set("X-Persona-Min-Hub-Protocol", "1")
	selfResp, err := peerClient.Do(selfReq)
	if err != nil {
		t.Fatal(err)
	}
	selfBody := readVoiceTestBody(t, selfResp)
	selfResp.Body.Close()
	if selfResp.StatusCode != http.StatusOK || !strings.Contains(string(selfBody), `"id":"box"`) {
		t.Fatalf("memberA with matching X-Persona-Peer-Local=%s = %d %s, want 200 with box", hubA, selfResp.StatusCode, selfBody)
	}

	// Public source must still be rejected even with matching hub ID.
	pubReq, _ := http.NewRequest(http.MethodGet, "http://peer/api/v1/machines", nil)
	pubReq.Header.Set(hdrPeerTTL, itoa(meshTTL))
	pubReq.Header.Set(hdrPeerSource, "public 203.0.113.10 tls")
	pubReq.Header.Set(hdrPeerLocal, hubA)
	pubResp, err := peerClient.Do(pubReq)
	if err != nil {
		t.Fatal(err)
	}
	pubBody := readVoiceTestBody(t, pubResp)
	pubResp.Body.Close()
	if pubResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("memberA with public source and X-Persona-Peer-Local=%s = %d %s, want 401", hubA, pubResp.StatusCode, pubBody)
	}

	// Transit hop (memberB -> memberA -> center): memberA must strip X-Persona-Peer-Local on transit so memberB
	// cannot launder a spoofed X-Persona-Peer-Local=hubA through memberA's peer link to center.
	t.Run("transit_hop_strips_peer_local", func(t *testing.T) {
		transitCenter := startVoiceMeshHub(t, hubC, "Center", nil, nil, "")
		transitA := startVoiceMeshHub(t, hubA, "TransitA", nil, nil, "")
		transitB := startVoiceMeshHub(t, hubB, "TransitB", nil, nil, "")

		joinHubs(t, transitA.testHub, transitCenter.testHub)
		transitA.waitCenter(t, hubC)
		transitCenter.waitCenter(t, hubC)
		joinHubs(t, transitB.testHub, transitA.testHub)
		transitB.waitCenter(t, hubC)

		eventually(t, 15*time.Second, "transitB linked to transitA and both know center", func() bool {
			return transitB.h.peerLinkTo(hubA) != nil && transitA.h.peerLinkTo(hubC) != nil
		})

		linkBA := transitB.h.peerLinkTo(hubA)
		if linkBA == nil || linkBA.Transport == nil {
			t.Fatal("transitB has no peer transport to transitA")
		}
		transitClient := &http.Client{Transport: linkBA.Transport}
		req, _ := http.NewRequest(http.MethodGet, "http://peer/api/v1/machines", nil)
		req.Header.Set(hdrPeerTTL, itoa(meshTTL))
		req.Header.Set(hdrPeerSource, "lan 127.0.0.1 plain")
		req.Header.Set(hdrPeerLocal, hubA)
		resp, err := transitClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readVoiceTestBody(t, resp)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("transitB laundering X-Persona-Peer-Local=%s via transitA = %d %s, want 401", hubA, resp.StatusCode, body)
		}
	})
}
