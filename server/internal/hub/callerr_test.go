package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

// The 499 mapping keys on the HTTP request context being cancelled (the client left), not on the error type alone:
// a hub-internal context.Canceled failure on a still-connected request stays the generic 502 (#19729 review).
func TestCallErrClientCanceledRequestIs499(t *testing.T) {
	// Client gone: the request context is cancelled, even if the propagated error is a coded rpc wrapper.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m/s/items", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	callErr(w, req, &rpc.Error{Code: "internal", Message: "context canceled"})
	if w.Code != statusClientClosedRequest || w.Body.Len() != 0 {
		t.Fatalf("cancelled request: code=%d body=%q, want bare 499", w.Code, w.Body.String())
	}

	// Still-connected request but the call failed with context.Canceled (hub-internal cancellation): 502 internal.
	live := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/readiness", nil)
	w2 := httptest.NewRecorder()
	callErr(w2, live, context.Canceled)
	if w2.Code != http.StatusBadGateway {
		t.Fatalf("live request with canceled error: code=%d, want 502", w2.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(w2.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "internal" {
		t.Fatalf("body code = %v, want internal", body["code"])
	}

	// The hub's own deadline with the client still waiting stays 502.
	w3 := httptest.NewRecorder()
	callErr(w3, httptest.NewRequest(http.MethodGet, "/x", nil), context.DeadlineExceeded)
	if w3.Code != http.StatusBadGateway {
		t.Fatalf("deadline: code=%d, want 502", w3.Code)
	}
}

func testGETReadCancellation(t *testing.T, h *Hub, path string, failureStatus int, failureLog string) {
	t.Helper()
	logs := capturedLog(h)
	handler := h.routes()
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"client canceled", statusClientClosedRequest},
		{"downstream canceled", failureStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs.Reset()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.status == statusClientClosedRequest {
				cancel()
			}
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
			r.RemoteAddr = "127.0.0.1:12345"
			r.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d; body = %q, log = %q", w.Code, tc.status, w.Body.String(), logs.String())
			}
			line := logs.String()
			if want := fmt.Sprintf(" GET %s -> %d (", path, tc.status); !strings.Contains(line, want) {
				t.Fatalf("log = %q, want a request line containing %q", line, want)
			}
			if tc.status == statusClientClosedRequest {
				if w.Body.Len() != 0 || strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, ")\n") {
					t.Fatalf("want an empty response and only the 499 request line; body = %q, log = %q", w.Body.String(), line)
				}
				return
			}
			if body := errorResponse(t, w); body["code"] != "internal" || !strings.Contains(line, failureLog) {
				t.Fatalf("want the internal error and its log; body = %v, log = %q", body, line)
			}
		})
	}
}

func TestCallErrRefusedSend(t *testing.T) {
	w := httptest.NewRecorder()
	callErr(w, httptest.NewRequest(http.MethodGet, "/", nil), fmt.Errorf("send: %w", &rpc.Error{Code: "input_draft", Message: "输入框里有字",
		Data: json.RawMessage(`{"delivered":"none","draft":"❯ hi","clearable":"hi"}`)}))
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusConflict || body["code"] != "input_draft" || body["error"] != "输入框里有字" ||
		body["delivered"] != "none" || body["clearable"] != "hi" {
		t.Fatalf("%d %v", w.Code, body)
	}
	// Old apps read only error: it is the message they show.
	w = httptest.NewRecorder()
	callErr(w, httptest.NewRequest(http.MethodGet, "/", nil), &rpc.Error{Message: "socket closed", Data: json.RawMessage(`{"delivered":"unknown"}`)})
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusBadGateway || body["delivered"] != "unknown" || body["error"] != "socket closed" {
		t.Fatalf("%d %v", w.Code, body)
	}
	w = httptest.NewRecorder()
	callErr(w, httptest.NewRequest(http.MethodGet, "/", nil), errors.New("plain"))
	if w.Code != http.StatusBadGateway {
		t.Fatal(w.Code)
	}
}

// A page read whose client went away is the client's 499, not the hub's 502 (#19306); a read the hub itself gave up on
// (its own deadline, the client still waiting) and a plain node failure stay 502.
func TestReadCallErrClientGone(t *testing.T) {
	canceled := &rpc.Error{Code: "internal", Message: "context canceled"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	readCallErr(w, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m/s/items", nil).WithContext(ctx), canceled)
	if w.Code != statusClientClosedRequest || w.Body.Len() != 0 {
		t.Fatalf("client gone: %d %q", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	readCallErr(w, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m/s/items", nil), context.DeadlineExceeded)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("hub deadline with the client waiting: %d", w.Code)
	}

	expired, stop := context.WithTimeout(context.Background(), 0)
	defer stop()
	<-expired.Done()
	w = httptest.NewRecorder()
	readCallErr(w, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m/s/items", nil).WithContext(expired), canceled)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("expired request context is not a client that left: %d", w.Code)
	}
}

func TestCallErrEffortChangePending(t *testing.T) {
	w := httptest.NewRecorder()
	callErr(w, httptest.NewRequest(http.MethodGet, "/", nil), &rpc.Error{Code: "effort_change_pending", Message: "Thinking effort will change after this turn.",
		Data: json.RawMessage(`{"delivered":"none","effort":"high"}`)})
	body := errorResponse(t, w)
	if w.Code != http.StatusConflict || body["code"] != "effort_change_pending" || body["delivered"] != "none" || body["effort"] != "high" {
		t.Fatalf("%d %v", w.Code, body)
	}
}

func TestRequestID(t *testing.T) {
	if requestID("1a2b3c4d") != "1a2b3c4d" {
		t.Fatal("a client id is kept")
	}
	for _, bad := range []string{"", "x", "id with spaces", strings.Repeat("a", 40), "token=secret"} {
		if id := requestID(bad); id == bad || len(id) != 8 {
			t.Fatalf("%q -> %q", bad, id)
		}
	}
}
