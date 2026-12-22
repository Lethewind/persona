package routeownertest

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
)

// MethodPathFixture is a Hub's prefix router with its reports and receipt store. The callbacks keep this package
// independent of the Hub root package, whose tests own the concrete fixture.
type MethodPathFixture struct {
	Token         string
	ExtensionAPIs func(next http.Handler, mux *http.ServeMux) http.Handler
	Report        func(manager string, report *extwire.Report) *extwire.Report
	Store         interface {
		ClientOp(context.Context, string) (*db.ClientOp, error)
	}
}

// MethodPathChecks covers method+path selection under one prefix, receipts on a matched write, and the recording
// history reads that stay with Core even when a legacy report claims the whole prefix.
func MethodPathChecks(t *testing.T, f MethodPathFixture) {
	t.Helper()
	const kind = "recording_update"
	f.Report("m-c4b", &extwire.Report{APIs: []extwire.APIPrefix{
		{Prefix: "recordings", Routes: []string{"PUT /{id}"}, Receipts: []extwire.APIReceipt{{Method: http.MethodPut, Path: "/*", Kind: kind}}},
		{Prefix: "recordings", Routes: []string{"POST /{id}/photos"}},
	}})
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/recordings/", func(http.ResponseWriter, *http.Request) {})
	core := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	handler := f.ExtensionAPIs(core, mux)
	serve := func(method, path, body string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+f.Token)
		req.Header.Set("X-Persona-Client-Protocol", "2")
		req.Header.Set("X-Persona-Min-Hub-Protocol", "1")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := serve(http.MethodPut, "/api/v1/recordings/r1", `{"client_id":"c4b"}`); code != http.StatusServiceUnavailable {
		t.Fatalf("declared PUT status=%d, want offline relay 503", code)
	}
	sum := sha256.Sum256([]byte(compat.ReplyHashPrefix() + kind + ":c4b"))
	sum[6], sum[8] = sum[6]&0x0f|0x80, sum[8]&0x3f|0x80
	id := fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
	op, err := f.Store.ClientOp(t.Context(), id)
	if err != nil || op == nil || op.Kind != kind {
		t.Fatalf("receipt %s: op=%+v err=%v, want kind %s", id, op, err, kind)
	}
	if code := serve(http.MethodPost, "/api/v1/recordings/r1/photos", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("second declared API status=%d, want offline relay 503", code)
	}
	// A wildcard PUT /{id} must not capture the more specific literal day-audio route.
	if code := serve(http.MethodPut, "/api/v1/recordings/day-audio-upload", ""); code != http.StatusNoContent {
		t.Errorf("wildcard captured literal day-audio-upload: status=%d, want Core 204", code)
	}
	// An escaped slash remains one id segment for both route selection and the migratable classifier.
	if code := serve(http.MethodPut, "/api/v1/recordings/r%2F1", ""); code != http.StatusServiceUnavailable {
		t.Errorf("escaped recording id status=%d, want delegated offline relay 503", code)
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/recordings/r1"},
		{http.MethodPost, "/api/v1/recordings/r1/stop"},
	} {
		if code := serve(tc.method, tc.path, ""); code != http.StatusNoContent {
			t.Errorf("undeclared %s %s status=%d, want Core 204", tc.method, tc.path, code)
		}
	}

	f.Report("m-c4b", &extwire.Report{APIs: []extwire.APIPrefix{
		{Prefix: "recordings", Routes: []string{"PUT /{id}"}},
		{Prefix: "recordings", Routes: []string{"PUT /day-audio-upload"}},
	}})
	if code := serve(http.MethodPut, "/api/v1/recordings/day-audio-upload", ""); code != http.StatusServiceUnavailable {
		t.Errorf("explicitly declared day-audio-upload status=%d, want offline relay 503", code)
	}

	f.Report("m-c4b", &extwire.Report{APIs: []extwire.APIPrefix{
		{Prefix: "recordings", Routes: []string{"PUT /{id}"}},
		{Prefix: "recordings"}, // a legacy whole-prefix item must not capture the KB reads either.
	}})
	for _, path := range []string{
		"/api/v1/recordings/r1/photos", "/api/v1/recordings/r1/photos/2",
		"/api/v1/recordings/r1/artifacts", "/api/v1/recordings/r1/artifacts/2",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			if code := serve(method, path, ""); code != http.StatusNoContent {
				t.Errorf("%s %s status=%d, want Core 204", method, path, code)
			}
		}
	}
	if code := serve(http.MethodDelete, "/api/v1/kb/recordings/r1", ""); code != http.StatusNoContent {
		t.Errorf("KB recording delete status=%d, want Core 204", code)
	}
}
