package clientoptest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// BodyIDWrapper is the Hub's receipt wrapper for routes whose body names the operation.
type BodyIDWrapper func(kind string, next http.HandlerFunc) http.HandlerFunc

// PostManagerJSON sends an authenticated app request with manager selection by header or query and decodes its
// JSON response for receipt assertions.
func PostManagerJSON[T any](t *testing.T, h http.Handler, token, path, body, manager string, viaHeader bool) (int, T) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	if manager != "" && viaHeader {
		req.Header.Set(assistantwire.ManagerHeader, manager)
	} else if manager != "" {
		query := req.URL.Query()
		query.Set(assistantwire.ManagerQuery, manager)
		req.URL.RawQuery = query.Encode()
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var out T
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// CheckBodyIDReceipts exercises same-id replay, conflicting bodies, passthrough without an id, and reclaim of an
// unknown follow-up. markFollowupUnknown changes the saved follow-up operation to unknown as a restart does.
func CheckBodyIDReceipts(t *testing.T, wrap BodyIDWrapper, justMeKind, followupKind string, markFollowupUnknown func()) {
	t.Helper()
	var calls atomic.Int32
	handler := wrap(justMeKind, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"client_msg_id":"just-me-x"}`))
	})
	post := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
		return rec
	}
	const p = "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/just-me"
	body := `{"id":"A0000000-0000-4000-8000-000000000001","text":"hello"}`
	if rec := post(p, body); rec.Code != http.StatusOK || calls.Load() != 1 {
		t.Fatalf("first: %d %d", rec.Code, calls.Load())
	}
	if rec := post(p, body); rec.Code != http.StatusOK || calls.Load() != 1 || !strings.Contains(rec.Body.String(), "just-me-x") {
		t.Fatalf("repeat: %d %s, %d calls", rec.Code, rec.Body, calls.Load())
	}
	if rec := post(p, `{"id":"a0000000-0000-4000-8000-000000000001","text":"another"}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "op_id_reused") {
		t.Fatalf("another body: %d %s", rec.Code, rec.Body)
	}
	if rec := post(strings.Replace(p, "0f8fad5b", "1f8fad5b", 1), body); rec.Code != http.StatusConflict {
		t.Fatalf("another recording: %d", rec.Code)
	}
	if rec := post(p, `{"id":"not-a-uuid"}`); rec.Code != http.StatusOK || calls.Load() != 2 {
		t.Fatalf("no id: %d %d", rec.Code, calls.Load())
	}

	fu := wrap(followupKind, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"created":true}`))
	})
	rec := httptest.NewRecorder()
	fbody := `{"id":"b0000000-0000-4000-8000-000000000001","text":"draft it"}`
	fu(rec, httptest.NewRequest("POST", "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/followup", strings.NewReader(fbody)))
	n := calls.Load()
	markFollowupUnknown()
	if !strings.Contains(rec.Body.String(), "created") {
		t.Fatalf("follow-up: %s", rec.Body)
	}
	rec = httptest.NewRecorder()
	fu(rec, httptest.NewRequest("POST", "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/followup", strings.NewReader(fbody)))
	if rec.Code != http.StatusOK || calls.Load() != n+1 {
		t.Fatalf("an unknown follow-up did not run again: %d, %d calls", rec.Code, calls.Load()-n)
	}
}

// BodyIDFailureHarness is a fresh receipt store and call counter for one failure case.
type BodyIDFailureHarness struct {
	Wrap  BodyIDWrapper
	Calls *atomic.Int32
}

// CheckBodyIDFailureReplays checks that definite manager failures are stored and replayed without a second relay.
func CheckBodyIDFailureReplays(t *testing.T, kind string, newHarness func() BodyIDFailureHarness) {
	t.Helper()
	for _, c := range []struct {
		status     int
		body, want string
	}{
		{http.StatusServiceUnavailable, `{"code":"machine_offline","error":"offline"}`, "machine_offline"},
		{http.StatusNotFound, `{"code":"recording_not_found","error":"no such recording"}`, "recording_not_found"},
		{http.StatusBadGateway, `{"error":"relay failed"}`, "relay failed"},
	} {
		h := newHarness()
		handler := h.Wrap(kind, func(w http.ResponseWriter, r *http.Request) {
			h.Calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		})
		const p = "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/just-me"
		body := `{"id":"a0000000-0000-4000-8000-000000000001","text":"hello"}`
		for i := range 2 {
			rec := httptest.NewRecorder()
			handler(rec, httptest.NewRequest("POST", p, strings.NewReader(body)))
			if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.want) || h.Calls.Load() != 1 {
				t.Fatalf("%d, call %d: %d %s, %d calls", c.status, i+1, rec.Code, rec.Body, h.Calls.Load())
			}
		}
	}
}
