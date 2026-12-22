package recordingext

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGatewayFailClosedBeforeInitAndRejectsForgedCallers(t *testing.T) {
	t.Setenv(captureTokenEnv, "c5c-test-token")
	gateway := newRecordingGateway()

	for _, path := range []string{
		"/api/v1/recordings", "/api/v1/recordings/rec-1", "/capture/active",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		gateway.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("pre-init %s status = %d, want 503", path, rec.Code)
		}
	}

	var businessCalls atomic.Int32
	gateway.app.Store(&runtimeApp{api: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		businessCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})})

	tests := []struct {
		name   string
		path   string
		header http.Header
		want   int
	}{
		{name: "missing public token", path: "/api/v1/recordings/rec-1", want: http.StatusUnauthorized},
		{name: "wrong public token", path: "/api/v1/recordings/rec-1", header: http.Header{
			"Authorization": []string{"Bearer wrong"},
		}, want: http.StatusUnauthorized},
		{name: "forged role", path: "/api/v1/recordings/rec-1", header: http.Header{
			"Authorization":    []string{"Bearer c5c-test-token"},
			"X-Persona-Role":   []string{"owner"},
			"X-Persona-Device": []string{"forged"},
		}, want: http.StatusForbidden},
		{name: "missing capture token", path: "/capture/recordings/rec-1/stop", want: http.StatusUnauthorized},
		{name: "wrong capture token", path: "/capture/recordings/rec-1/stop", header: http.Header{
			"Authorization": []string{"Bearer wrong"},
		}, want: http.StatusUnauthorized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, nil)
			req.Header = tc.header.Clone()
			rec := httptest.NewRecorder()
			gateway.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
	if calls := businessCalls.Load(); calls != 0 {
		t.Fatalf("rejected requests reached the business handler %d times", calls)
	}

	req := httptest.NewRequest(http.MethodGet, "/private/undeclared", nil)
	rec := httptest.NewRecorder()
	gateway.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("undeclared path status = %d, want 404", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, "recording_http_not_declared") {
		t.Fatalf("undeclared path body = %q", body)
	}
}
