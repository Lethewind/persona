package volc

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"
)

type roleHeaderCase struct {
	name   string
	values []string
}

var rejectedRoleCases = []roleHeaderCase{
	{name: "multi empty then readonly", values: []string{"", "readonly"}},
	{name: "multi empty then extension", values: []string{"", "extension"}},
	{name: "multi full then readonly", values: []string{"full", "readonly"}},
	{name: "multi readonly then full", values: []string{"readonly", "full"}},
	{name: "multi full then extension", values: []string{"full", "extension"}},
	{name: "multi full then full", values: []string{"full", "full"}},
	{name: "multi empty then empty", values: []string{"", ""}},
	{name: "explicit empty", values: []string{""}},
	{name: "whitespace only", values: []string{"   "}},
	{name: "tab only", values: []string{"\t"}},
	{name: "comma joined full readonly", values: []string{"full, readonly"}},
	{name: "comma joined full full", values: []string{"full, full"}},
	{name: "case mismatch FULL", values: []string{"FULL"}},
	{name: "case mismatch Full", values: []string{"Full"}},
	{name: "restricted readonly", values: []string{"readonly"}},
	{name: "restricted extension", values: []string{"extension"}},
	{name: "restricted answer", values: []string{"answer"}},
	{name: "restricted scoped", values: []string{"scoped"}},
	{name: "unknown admin", values: []string{"admin"}},
}

var rejectedNonCanonicalHeaders = []struct {
	name   string
	header http.Header
}{
	{
		name:   "non-canonical restricted",
		header: http.Header{"x-persona-role": {"readonly"}},
	},
	{
		name:   "non-canonical explicit empty",
		header: http.Header{"x-persona-role": {""}},
	},
	{
		name:   "canonical full plus non-canonical restricted",
		header: http.Header{wire.HeaderRole: {"full"}, "x-persona-role": {"readonly"}},
	},
	{
		name:   "canonical full plus non-canonical duplicate full",
		header: http.Header{wire.HeaderRole: {"full"}, "x-persona-role": {"full"}},
	},
	{
		name:   "two non-canonical duplicate full",
		header: http.Header{"x-persona-role": {"full"}, "X-PERSONA-ROLE": {"full"}},
	},
}

func volcRoleHeaders(values []string) http.Header {
	if values == nil {
		return nil
	}
	h := http.Header{}
	for _, v := range values {
		h.Add(wire.HeaderRole, v)
	}
	return h
}

func volcErrorCode(t *testing.T, body []byte) string {
	t.Helper()
	var resp struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("unmarshal error body %q: %v", body, err)
	}
	return resp.Code
}

func TestVolcRoutesRoleHeaderValidation(t *testing.T) {
	fake(t)
	pl := testPlugin(t, Form{}, "secret-key")
	srv := httptest.NewServer(pl.Handler())
	t.Cleanup(srv.Close)

	type routeSpec struct {
		name   string
		method string
		path   string
		body   string
	}
	routes := []routeSpec{
		{name: "transcription info", method: http.MethodGet, path: "/transcription/volc/info"},
		{name: "transcription ws http", method: http.MethodGet, path: "/transcription/volc/ws"},
		{name: "speech info", method: http.MethodGet, path: "/speech/volc/info"},
		{name: "speech speak", method: http.MethodPost, path: "/speech/volc/speak", body: `{"text":"hello"}`},
	}

	for _, rt := range routes {
		t.Run(rt.name, func(t *testing.T) {
			for _, tc := range rejectedRoleCases {
				t.Run("reject/"+tc.name, func(t *testing.T) {
					var bodyReader io.Reader
					if rt.body != "" {
						bodyReader = strings.NewReader(rt.body)
					}
					req, err := http.NewRequest(rt.method, srv.URL+rt.path, bodyReader)
					if err != nil {
						t.Fatal(err)
					}
					for _, v := range tc.values {
						req.Header.Add(wire.HeaderRole, v)
					}
					res, err := http.DefaultClient.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					body, _ := io.ReadAll(res.Body)
					_ = res.Body.Close()
					if res.StatusCode != http.StatusForbidden {
						t.Fatalf("%s %s status = %d, want 403; body=%s", rt.method, rt.path, res.StatusCode, body)
					}
					if code := volcErrorCode(t, body); code != "forbidden" {
						t.Fatalf("%s %s code = %q, want forbidden; body=%s", rt.method, rt.path, code, body)
					}
				})
			}

			for _, nc := range rejectedNonCanonicalHeaders {
				t.Run("reject/"+nc.name, func(t *testing.T) {
					var bodyReader io.Reader
					if rt.body != "" {
						bodyReader = strings.NewReader(rt.body)
					}
					req := httptest.NewRequest(rt.method, rt.path, bodyReader)
					req.Header = nc.header.Clone()
					rec := httptest.NewRecorder()
					pl.Handler().ServeHTTP(rec, req)
					if rec.Code != http.StatusForbidden {
						t.Fatalf("ServeHTTP %s %s status = %d, want 403; body=%s", rt.method, rt.path, rec.Code, rec.Body.String())
					}
					if code := volcErrorCode(t, rec.Body.Bytes()); code != "forbidden" {
						t.Fatalf("ServeHTTP %s %s code = %q, want forbidden; body=%s", rt.method, rt.path, code, rec.Body.String())
					}
				})
			}
		})
	}

	// WebSocket handshake on /transcription/volc/ws must be rejected before upgrade.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/transcription/volc/ws"
	for _, tc := range rejectedRoleCases {
		t.Run("ws_reject/"+tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			c, res, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: volcRoleHeaders(tc.values)})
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
			if code := volcErrorCode(t, body); code != "forbidden" {
				t.Fatalf("ws dial code = %q, want forbidden; body=%s", code, body)
			}
		})
	}

	if jobs := pl.jobs.Load(); jobs != 0 {
		t.Fatalf("pl.jobs = %d, want 0", jobs)
	}
	if speaks := pl.speaks.Load(); speaks != 0 {
		t.Fatalf("pl.speaks = %d, want 0", speaks)
	}
}

func TestVolcRoutesRoleHeaderAllowed(t *testing.T) {
	pl := testPlugin(t, Form{}, "")
	srv := httptest.NewServer(pl.Handler())
	t.Cleanup(srv.Close)

	allowedCases := []struct {
		name   string
		values []string
	}{
		{name: "absent header", values: nil},
		{name: "single full", values: []string{"full"}},
		{name: "trimmed full", values: []string{" full "}},
		{name: "tab trimmed full", values: []string{"\tfull\t"}},
	}

	for _, path := range []string{"/transcription/volc/info", "/speech/volc/info"} {
		for _, tc := range allowedCases {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				for _, v := range tc.values {
					req.Header.Add(wire.HeaderRole, v)
				}
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(res.Body)
				_ = res.Body.Close()
				if res.StatusCode != http.StatusOK {
					t.Fatalf("GET %s status = %d, want 200; body=%s", path, res.StatusCode, body)
				}
			})
		}

		t.Run(path+"/single non-canonical full", func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header = http.Header{"x-persona-role": {"full"}}
			rec := httptest.NewRecorder()
			pl.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("ServeHTTP GET %s status = %d, want 200; body=%s", path, rec.Code, rec.Body.String())
			}
		})
	}

	// Single "full" reaches speak validation (503 no_upstream because no key is configured, not 403).
	for _, tc := range allowedCases {
		t.Run("/speech/volc/speak/"+tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, srv.URL+"/speech/volc/speak", bytes.NewBufferString(`{"text":"hello"}`))
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range tc.values {
				req.Header.Add(wire.HeaderRole, v)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("POST /speech/volc/speak status = %d, want 503; body=%s", res.StatusCode, body)
			}
			if code := volcErrorCode(t, body); code != "no_upstream" {
				t.Fatalf("POST /speech/volc/speak code = %q, want no_upstream; body=%s", code, body)
			}
		})
	}

	// The manager (no role header) and a full device still upgrade the transcription WebSocket.
	for _, tc := range []struct {
		name   string
		values []string
	}{
		{name: "manager", values: nil},
		{name: "full device", values: []string{"full"}},
	} {
		t.Run("ws allowed/"+tc.name, func(t *testing.T) {
			handlerDone := make(chan struct{})
			wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				pl.Handler().ServeHTTP(w, r)
				if r.URL.Path == "/transcription/volc/ws" {
					close(handlerDone)
				}
			}))
			t.Cleanup(wsSrv.Close)
			wsURL := "ws" + strings.TrimPrefix(wsSrv.URL, "http") + "/transcription/volc/ws"
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			c, res, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: volcRoleHeaders(tc.values)})
			if res != nil && res.Body != nil {
				_ = res.Body.Close()
			}
			if err != nil {
				t.Fatalf("expected the WebSocket upgrade to succeed: %v", err)
			}
			_ = c.CloseNow()
			select {
			case <-handlerDone: // job.run has returned and no longer reads the test's timing variables
			case <-ctx.Done():
				t.Fatal("the transcription handler did not return after the connection closed")
			}
		})
	}
}
