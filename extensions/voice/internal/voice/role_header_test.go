package voice

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/voice/voicetest"
	extwire "github.com/nwverse/persona/sdk/go/wire"
)

// fakeSpoken is the audio speakingUpstream says a text with, per delta: the built-in's fake dialect's tenth of a second
// at 8 kHz (the package has no fake dialect: a live upstream says it).
const fakeSpoken = 1600

// speakingUpstream is a live service that reads any text aloud as two deltas of fakeSpoken bytes.
func speakingUpstream(t *testing.T) *fakeUpstream {
	return newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		switch f["type"] {
		case "session.start":
			started(u, c)
		case "session.commentary.append":
			u.send(c, replyEvent("response.created"))
			u.send(c, audioDelta(make([]byte, fakeSpoken)))
			u.send(c, audioDelta(make([]byte, fakeSpoken)))
			u.send(c, replyEvent("response.completed"))
		}
	})
}

type roleHeaderCase struct {
	name   string
	values []string
}

func roleHeaders(values []string) http.Header {
	if values == nil {
		return nil
	}
	h := http.Header{}
	for _, v := range values {
		h.Add(extwire.HeaderRole, v)
	}
	return h
}

func addRoleHeaders(h http.Header, values []string) {
	for _, v := range values {
		h.Add(extwire.HeaderRole, v)
	}
}

func TestCallerRoleNonCanonicalKeys(t *testing.T) {
	for _, tc := range []struct {
		name     string
		header   http.Header
		allowed  []string
		wantRole string
		wantOK   bool
	}{
		{
			name: "single lowercase full", header: http.Header{"x-persona-role": {roleFull}},
			allowed: []string{roleFull, roleExtension}, wantRole: roleFull, wantOK: true,
		},
		{
			name: "single uppercase extension", header: http.Header{"X-PERSONA-ROLE": {roleExtension}},
			allowed: []string{roleFull, roleExtension}, wantRole: roleExtension, wantOK: true,
		},
		{
			name:    "canonical and lowercase duplicate full",
			header:  http.Header{extwire.HeaderRole: {roleFull}, "x-persona-role": {roleFull}},
			allowed: []string{roleFull, roleExtension},
		},
		{
			name:    "two non-canonical duplicate extensions",
			header:  http.Header{"x-persona-role": {roleExtension}, "X-PERSONA-ROLE": {roleExtension}},
			allowed: []string{roleFull, roleExtension},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &http.Request{Header: tc.header}
			role, ok := callerRole(r, tc.allowed...)
			if role != tc.wantRole || ok != tc.wantOK {
				t.Fatalf("callerRole() = (%q, %t), want (%q, %t)", role, ok, tc.wantRole, tc.wantOK)
			}
		})
	}
}

var commonRejectedRoleCases = []roleHeaderCase{
	{name: "multi empty then readonly", values: []string{"", "readonly"}},
	{name: "multi empty then extension", values: []string{"", "extension"}},
	{name: "multi empty then answer", values: []string{"", "answer"}},
	{name: "multi full then readonly", values: []string{"full", "readonly"}},
	{name: "multi readonly then full", values: []string{"readonly", "full"}},
	{name: "multi full then full", values: []string{"full", "full"}},
	{name: "multi empty then empty", values: []string{"", ""}},
	{name: "explicit empty", values: []string{""}},
	{name: "whitespace only", values: []string{"   "}},
	{name: "tab only", values: []string{"\t"}},
	{name: "comma joined full readonly", values: []string{"full, readonly"}},
	{name: "comma joined full full", values: []string{"full, full"}},
	{name: "case mismatch FULL", values: []string{"FULL"}},
	{name: "case mismatch Full", values: []string{"Full"}},
	{name: "restricted answer", values: []string{"answer"}},
	{name: "restricted readonly", values: []string{"readonly"}},
	{name: "restricted scoped", values: []string{"scoped"}},
	{name: "unknown admin", values: []string{"admin"}},
}

func TestWSRoleHeaderRejectedBeforeUpgrade(t *testing.T) {
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		t.Errorf("unexpected upstream frame on rejected /ws request: %v", f)
	})
	pl := New(Config{Providers: []Provider{{ID: "rt", URL: up.url(), Models: []string{"m1"}}}}, "http://127.0.0.1:1", "hubtoken", log.New(io.Discard, "", 0))
	srv := httptest.NewServer(pl.Handler())
	t.Cleanup(srv.Close)

	cases := append([]roleHeaderCase(nil), commonRejectedRoleCases...)
	cases = append(cases,
		roleHeaderCase{name: "multi full then extension", values: []string{"full", "extension"}},
		roleHeaderCase{name: "multi extension then full", values: []string{"extension", "full"}},
		roleHeaderCase{name: "multi extension then extension", values: []string{"extension", "extension"}},
		roleHeaderCase{name: "comma joined full extension", values: []string{"full, extension"}},
		roleHeaderCase{name: "case mismatch EXTENSION", values: []string{"EXTENSION"}},
		roleHeaderCase{name: "case mismatch Extension", values: []string{"Extension"}},
	)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			c, res, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: roleHeaders(tc.values)})
			if c != nil {
				_ = c.CloseNow()
				t.Fatalf("expected handshake rejection, but WebSocket upgraded for %q", tc.values)
			}
			if err == nil || res == nil {
				t.Fatalf("expected HTTP 403 handshake failure, got res=%v err=%v", res, err)
			}
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusForbidden {
				t.Fatalf("ws dial status = %d, want 403; body=%s", res.StatusCode, body)
			}
			if got := res.Header.Get("Upgrade"); got != "" {
				t.Fatalf("expected no Upgrade header on rejected handshake, got %q", got)
			}
			if code := errorCode(t, body); code != codeForbidden {
				t.Fatalf("ws dial error code = %q, want %q; body=%s", code, codeForbidden, body)
			}

			// Plain HTTP GET without upgrade headers must also return 403, proving auth runs before websocket.Accept.
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/ws", nil)
			if err != nil {
				t.Fatal(err)
			}
			addRoleHeaders(req.Header, tc.values)
			httpRes, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			httpBody, _ := io.ReadAll(httpRes.Body)
			_ = httpRes.Body.Close()
			if httpRes.StatusCode != http.StatusForbidden || errorCode(t, httpBody) != codeForbidden {
				t.Fatalf("plain GET /ws = %d %s, want 403 %s", httpRes.StatusCode, httpBody, codeForbidden)
			}
		})
	}

	// Non-canonical map keys on direct Handler.ServeHTTP must also fail closed before websocket.Accept.
	for _, nc := range []struct {
		name   string
		header http.Header
	}{
		{"non-canonical restricted", http.Header{"x-persona-role": {"readonly"}}},
		{"canonical full plus non-canonical restricted", http.Header{extwire.HeaderRole: {roleFull}, "x-persona-role": {"readonly"}}},
	} {
		t.Run(nc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/ws", nil)
			req.Header = nc.header
			rec := httptest.NewRecorder()
			pl.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || errorCode(t, rec.Body.Bytes()) != codeForbidden {
				t.Fatalf("ServeHTTP /ws = %d %s, want 403 %s", rec.Code, rec.Body.String(), codeForbidden)
			}
		})
	}

	if calls := pl.calls.Load(); calls != 0 {
		t.Fatalf("pl.calls = %d, want 0", calls)
	}
	if active := pl.active.Load(); active != 0 {
		t.Fatalf("pl.active = %d, want 0", active)
	}
	if n := up.count(func(map[string]any) bool { return true }); n != 0 {
		t.Fatalf("upstream received %d frames, want 0", n)
	}
}

func TestWSRoleHeaderAllowedAndCanonicalized(t *testing.T) {
	hub := newFakeHub(t)
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		if f["type"] == "session.start" {
			u.send(c, map[string]any{"type": "session.started", "session": map[string]any{}})
		}
	})
	pl := testPlugin(t, Config{Providers: []Provider{{ID: "rt", URL: up.url(), Models: []string{"m1"}, Tools: new(true)}}}, hub.server(t))
	logs := captureLog(t, pl)

	for _, tc := range []struct {
		name      string
		values    []string
		wantRole  string
		wantTools []string
	}{
		{name: "absent header", values: nil, wantRole: "", wantTools: toolNames},
		{name: "single full", values: []string{roleFull}, wantRole: roleFull, wantTools: toolNames},
		{name: "trimmed full", values: []string{" full "}, wantRole: roleFull, wantTools: toolNames},
		{name: "single extension", values: []string{roleExtension}, wantRole: roleExtension, wantTools: []string{"ask_persona"}},
		{name: "trimmed extension", values: []string{"\textension\t"}, wantRole: roleExtension, wantTools: []string{"ask_persona"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hdrs []http.Header
			if tc.values != nil {
				hdrs = []http.Header{roleHeaders(tc.values)}
			}
			wantLog := `conversation opened (role "` + tc.wantRole + `")`
			beforeLogCount := strings.Count(logs.String(), wantLog)
			a := dialApp(t, pl, map[string]any{"type": "start"}, hdrs...)
			a.until(ofType("ready"))
			start := up.next("session.start")["session"].(map[string]any)
			decls, _ := start["tools"].([]any)
			var got []string
			for _, d := range decls {
				got = append(got, d.(map[string]any)["name"].(string))
			}
			if strings.Join(got, ",") != strings.Join(tc.wantTools, ",") {
				t.Fatalf("tools = %v, want %v", got, tc.wantTools)
			}
			waitFor(t, "canonical role log", func() bool { return strings.Count(logs.String(), wantLog) > beforeLogCount })
			_ = a.c.CloseNow()
		})
	}
}

func TestSpeakRoleHeaderValidation(t *testing.T) {
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		t.Errorf("unexpected upstream frame on rejected /speak request: %v", f)
	})
	plReject, srvReject, _ := speakPlugin(t, Config{Providers: []Provider{{ID: "rt", URL: up.url()}}})

	rejected := append([]roleHeaderCase(nil), commonRejectedRoleCases...)
	rejected = append(rejected,
		roleHeaderCase{name: "restricted extension", values: []string{roleExtension}},
		roleHeaderCase{name: "multi full then extension", values: []string{"full", "extension"}},
	)

	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, srvReject.URL+"/speak", strings.NewReader(`{"text":"hello"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			addRoleHeaders(req.Header, tc.values)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusForbidden || errorCode(t, body) != codeForbidden || res.Header.Get("Cache-Control") != "no-store" {
				t.Fatalf("POST /speak = %d %s (Cache-Control=%q), want 403 %s no-store", res.StatusCode, body, res.Header.Get("Cache-Control"), codeForbidden)
			}
		})
	}

	for _, nc := range []struct {
		name   string
		header http.Header
	}{
		{"non-canonical restricted", http.Header{"x-persona-role": {"readonly"}}},
		{"canonical full plus non-canonical restricted", http.Header{extwire.HeaderRole: {roleFull}, "x-persona-role": {"readonly"}}},
	} {
		t.Run("reject/"+nc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/speak", strings.NewReader(`{"text":"hello"}`))
			req.Header = nc.header
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			plReject.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || errorCode(t, rec.Body.Bytes()) != codeForbidden {
				t.Fatalf("ServeHTTP /speak = %d %s, want 403 %s", rec.Code, rec.Body.String(), codeForbidden)
			}
		})
	}

	if speaks := plReject.speaks.Load(); speaks != 0 {
		t.Fatalf("plReject.speaks = %d, want 0", speaks)
	}
	if n := up.count(func(map[string]any) bool { return true }); n != 0 {
		t.Fatalf("upstream received %d frames, want 0", n)
	}

	_, srvAllow, _ := speakPlugin(t, Config{Providers: []Provider{{ID: "rt", URL: speakingUpstream(t).url(), Key: "k"}}})
	for _, tc := range []roleHeaderCase{
		{name: "absent header", values: nil},
		{name: "single full", values: []string{roleFull}},
		{name: "trimmed full", values: []string{" full "}},
	} {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, srvAllow.URL+"/speak", strings.NewReader(`{"text":"hello"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			addRoleHeaders(req.Header, tc.values)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusOK || len(body) != 2*fakeSpoken {
				t.Fatalf("POST /speak = %d (%d bytes), want 200 (%d bytes)", res.StatusCode, len(body), 2*fakeSpoken)
			}
		})
	}
}

func TestTranscriptionRoleHeaderValidation(t *testing.T) {
	trFast(t)
	pl, srv, _, _ := trLive(t, voicetest.Script{})

	rejected := append([]roleHeaderCase(nil), commonRejectedRoleCases...)
	rejected = append(rejected,
		roleHeaderCase{name: "restricted extension", values: []string{roleExtension}},
		roleHeaderCase{name: "multi full then extension", values: []string{"full", "extension"}},
	)

	infoURL := srv.URL + "/transcription/" + TranscriptionContribution + "/info"
	wsHTTPURL := srv.URL + "/transcription/" + TranscriptionContribution + "/ws"

	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			// GET /transcription/{cid}/info
			req, err := http.NewRequest(http.MethodGet, infoURL, nil)
			if err != nil {
				t.Fatal(err)
			}
			addRoleHeaders(req.Header, tc.values)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusForbidden || errorCode(t, body) != codeForbidden {
				t.Fatalf("GET /transcription/info = %d %s, want 403 %s", res.StatusCode, body, codeForbidden)
			}

			// GET /transcription/{cid}/ws (WebSocket dial must fail at HTTP 403 before upgrade)
			trc, wsRes, dialErr := dialTr(t, srv, TranscriptionContribution, roleHeaders(tc.values))
			if trc != nil {
				_ = trc.c.CloseNow()
				t.Fatalf("expected transcription WS rejection, but upgraded for %q", tc.values)
			}
			if dialErr == nil || wsRes == nil {
				t.Fatalf("expected HTTP 403 transcription WS failure, got res=%v err=%v", wsRes, dialErr)
			}
			wsBody, _ := io.ReadAll(wsRes.Body)
			_ = wsRes.Body.Close()
			if wsRes.StatusCode != http.StatusForbidden || wsRes.Header.Get("Upgrade") != "" || errorCode(t, wsBody) != codeForbidden {
				t.Fatalf("WS /transcription/ws = %d upgrade=%q body=%s, want 403 %s", wsRes.StatusCode, wsRes.Header.Get("Upgrade"), wsBody, codeForbidden)
			}

			// Plain HTTP GET /transcription/{cid}/ws must also fail with 403 before websocket.Accept.
			plainReq, err := http.NewRequest(http.MethodGet, wsHTTPURL, nil)
			if err != nil {
				t.Fatal(err)
			}
			addRoleHeaders(plainReq.Header, tc.values)
			plainRes, err := http.DefaultClient.Do(plainReq)
			if err != nil {
				t.Fatal(err)
			}
			plainBody, _ := io.ReadAll(plainRes.Body)
			_ = plainRes.Body.Close()
			if plainRes.StatusCode != http.StatusForbidden || errorCode(t, plainBody) != codeForbidden {
				t.Fatalf("plain GET /transcription/ws = %d %s, want 403 %s", plainRes.StatusCode, plainBody, codeForbidden)
			}
		})
	}

	for _, nc := range []struct {
		name  string
		build func() http.Header
	}{
		{"non-canonical restricted", func() http.Header { return http.Header{"x-persona-role": {"readonly"}} }},
		{"canonical full plus non-canonical restricted", func() http.Header {
			return http.Header{extwire.HeaderRole: {roleFull}, "x-persona-role": {"readonly"}}
		}},
	} {
		for _, suffix := range []string{"/info", "/ws"} {
			t.Run("reject/"+nc.name+suffix, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "/transcription/"+TranscriptionContribution+suffix, nil)
				req.Header = nc.build()
				rec := httptest.NewRecorder()
				pl.Handler().ServeHTTP(rec, req)
				if rec.Code != http.StatusForbidden || errorCode(t, rec.Body.Bytes()) != codeForbidden {
					t.Fatalf("ServeHTTP /transcription%s = %d %s, want 403 %s", suffix, rec.Code, rec.Body.String(), codeForbidden)
				}
			})
		}
	}

	t.Run("unknown contribution remains 404", func(t *testing.T) {
		res, err := http.Get(srv.URL + "/transcription/other/info")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusNotFound || errorCode(t, body) != "not_found" {
			t.Fatalf("unknown contribution = %d %s, want 404 not_found", res.StatusCode, body)
		}
	})

	for _, tc := range []roleHeaderCase{
		{name: "absent header", values: nil},
		{name: "single full", values: []string{roleFull}},
		{name: "trimmed full", values: []string{" full "}},
	} {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, infoURL, nil)
			if err != nil {
				t.Fatal(err)
			}
			addRoleHeaders(req.Header, tc.values)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusOK {
				t.Fatalf("GET /transcription/info = %d %s, want 200", res.StatusCode, body)
			}
			var info extwire.TranscriptionInfo
			if err := json.Unmarshal(body, &info); err != nil || info.Protocol != extwire.TranscriptionProtocol {
				t.Fatalf("unexpected transcription info: %s (%v)", body, err)
			}

			trc, _, err := dialTr(t, srv, TranscriptionContribution, roleHeaders(tc.values))
			if err != nil {
				t.Fatalf("dialTr allowed %s: %v", tc.name, err)
			}
			trc.send(liveStart())
			trc.next(extwire.TFReady)
			trc.send(extwire.TranscriptionFrame{Type: extwire.TFEnd})
			trc.done()
		})
	}
}
