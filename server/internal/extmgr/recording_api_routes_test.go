package extmgr

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
)

type apiRouteFixture struct {
	h        *Manager
	hp       *hubExtension
	upstream *httptest.Server
	hits     atomic.Int32
}

func newAPIRouteFixture(t *testing.T, apiItems string, respond ...http.HandlerFunc) *apiRouteFixture {
	t.Helper()
	fx := &apiRouteFixture{}
	fx.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fx.hits.Add(1)
		if len(respond) > 0 && respond[0] != nil {
			respond[0](w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprintf(w, "extension %s %s escaped=%s device=%s role=%s forged=%s", r.Method, r.URL.Path, r.URL.EscapedPath(),
			r.Header.Get(extwire.HeaderDevice), r.Header.Get(extwire.HeaderRole), r.Header.Get("X-Persona-Forged"))
	}))
	t.Cleanup(fx.upstream.Close)

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "record"), []byte("#!/bin/sh\nexec "+exe+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{
		"manifest_version": 1, "id": "recording-api", "name": "Recording API", "version": "1.0.0",
		"engines": {"plugin_protocol": 1},
		"runtime": {"command": {%q: "bin/record"}, "http": true},
		"activation_events": ["on_startup"],
		"contributes": {"api": %s}
	}`, runtime.GOOS+"-"+runtime.GOARCH, apiItems)
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := extension.NewRegistry(dir, nil, nil, 0)
	p, err := reg.AddDev(dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	h := newTestManager(t)
	h.extensions = newExtensionsWith(h.cfg.dir, nil, h.logf, h)
	h.extensions.reg = reg
	target, _ := url.Parse(fx.upstream.URL)
	hp := &hubExtension{id: p.Record.ID, proc: &host.Proc{}, proxy: httputil.NewSingleHostReverseProxy(target)}
	h.extensions.byID[p.Record.ID] = hp
	mux := http.NewServeMux()
	core := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprintf(w, "core %s %s", r.Method, r.URL.Path)
	}
	mux.HandleFunc("/api/v1/recordings", core)
	mux.HandleFunc("/api/v1/recordings/", core)
	h.apiMux = mux
	fx.h = h
	fx.hp = hp
	return fx
}

func recordingAPIRequest(method, path, role string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	if role != "" {
		r.Header.Set(extwire.HeaderRole, role)
	}
	r.Header.Set(extwire.HeaderDevice, "phone-1")
	r.Header.Set("X-Persona-Forged", "caller")
	return r
}

func TestDelegatedRecordingRoutesByMethodAndPath(t *testing.T) {
	fx := newAPIRouteFixture(t, `[
		{"id":"recordings-write","prefix":"recordings","routes":[
			"PUT /{id}", "POST /{id}/photos", "POST /{id}/stop", "GET /{id}/audio"
		],"receipts":[{"method":"PUT","path":"/{id}","kind":"recording_update"}]},
		{"id":"recordings-legacy","prefix":"recordings"},
		{"id":"assistant-socket","prefix":"assistant"}
	]`)

	for _, tc := range []struct {
		method, path string
		want         string
	}{
		{http.MethodPut, "/api/v1/recordings/r1", "extension"},
		{http.MethodPost, "/api/v1/recordings/r1/photos", "extension"},
		{http.MethodPost, "/api/v1/recordings/r1/stop", "extension"},
		// The KB's stored media reads never leave Core, even with a whole-prefix legacy item present.
		{http.MethodGet, "/api/v1/recordings/r1/photos", "core"},
		{http.MethodHead, "/api/v1/recordings/r1/photos", "core"},
		{http.MethodGet, "/api/v1/recordings/r1/photos/2", "core"},
		{http.MethodHead, "/api/v1/recordings/r1/photos/2", "core"},
		{http.MethodGet, "/api/v1/recordings/r1/artifacts", "core"},
		{http.MethodHead, "/api/v1/recordings/r1/artifacts", "core"},
		{http.MethodGet, "/api/v1/recordings/r1/artifacts/2", "core"},
		{http.MethodHead, "/api/v1/recordings/r1/artifacts/2", "core"},
	} {
		before := fx.hits.Load()
		w := httptest.NewRecorder()
		fx.h.ServeHTTP(w, recordingAPIRequest(tc.method, tc.path, roleFull))
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: status=%d body=%q", tc.method, tc.path, w.Code, w.Body.String())
		}
		body := w.Body.String()
		if !strings.HasPrefix(body, tc.want+" ") {
			t.Errorf("%s %s: body=%q, want %s handler", tc.method, tc.path, body, tc.want)
		}
		after := fx.hits.Load()
		if tc.want == "extension" {
			if after != before+1 || !strings.Contains(body, "device=phone-1 role=full forged=") || strings.Contains(body, "forged=caller") {
				t.Errorf("%s %s: hits %d→%d body=%q", tc.method, tc.path, before, after, body)
			}
		} else if after != before {
			t.Errorf("%s %s reached the extension despite the Core reservation", tc.method, tc.path)
		}
	}

	// The audio socket is authenticated first, then delegated without entering h.serving.
	w := httptest.NewRecorder()
	fx.h.ServeHTTP(w, recordingAPIRequest(http.MethodGet, "/api/v1/recordings/r1/audio", roleFull))
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), "extension GET ") {
		t.Fatalf("audio socket: status=%d body=%q", w.Code, w.Body.String())
	}
	if got := fx.h.Serving(); got != 0 {
		t.Fatalf("Serving()=%d after the audio socket, want 0", got)
	}

	// Dictation is not a migratable recording route even though an extension reports the assistant prefix.
	assistantCalls := 0
	fx.h.opts.AssistantSocket = func(http.ResponseWriter, *http.Request) { assistantCalls++ }
	w = httptest.NewRecorder()
	fx.h.ServeHTTP(w, recordingAPIRequest(http.MethodGet, "/api/v1/assistant/dictation", roleFull))
	if assistantCalls != 1 || fx.hits.Load() != 4 {
		t.Fatalf("dictation: assistant calls=%d extension hits=%d", assistantCalls, fx.hits.Load())
	}

	// Invalid and guest identities are stopped before either handler.
	for _, role := range []string{"", "guest"} {
		before, assistantBefore := fx.hits.Load(), assistantCalls
		w = httptest.NewRecorder()
		fx.h.ServeHTTP(w, recordingAPIRequest(http.MethodGet, "/api/v1/recordings/r1/audio", role))
		if w.Code != http.StatusForbidden || fx.hits.Load() != before || assistantCalls != assistantBefore {
			t.Fatalf("role %q: status=%d hits=%d assistant=%d", role, w.Code, fx.hits.Load(), assistantCalls)
		}
	}

	// The report carries the method/path declarations to the hub.
	rep := fx.h.report()
	var routes []string
	for _, api := range rep.APIs {
		if api.Prefix == "recordings" && len(api.Routes) > 0 {
			routes = api.Routes
		}
	}
	if !slices.Contains(routes, "GET /{id}/audio") || !slices.Contains(routes, "PUT /{id}") {
		t.Fatalf("report routes = %v", routes)
	}
}

func TestLiteralRecordingRouteRequiresExactDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name    string
		routes  string
		wantDay string
	}{
		{"wildcard only", `["PUT /{id}"]`, "core"},
		{"exact declaration", `["PUT /{id}","PUT /day-audio-upload"]`, "extension"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newAPIRouteFixture(t, `[{"id":"recordings-write","prefix":"recordings","routes":`+tc.routes+`}]`)
			serve := func(path string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				fx.h.ServeHTTP(w, recordingAPIRequest(http.MethodPut, path, roleFull))
				return w
			}

			before := fx.hits.Load()
			w := serve("/api/v1/recordings/day-audio-upload")
			if w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), tc.wantDay+" ") {
				t.Fatalf("day-audio-upload: status=%d body=%q, want %s", w.Code, w.Body.String(), tc.wantDay)
			}
			if tc.wantDay == "core" && fx.hits.Load() != before {
				t.Fatal("wildcard PUT /{id} captured the literal Core route")
			}

			w = serve("/api/v1/recordings/rec-1")
			if w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), "extension PUT ") {
				t.Fatalf("ordinary recording: status=%d body=%q", w.Code, w.Body.String())
			}
			w = serve("/api/v1/recordings/r%2F1")
			if w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), "extension PUT ") ||
				!strings.Contains(w.Body.String(), "escaped=/api/v1/recordings/r%2F1") {
				t.Fatalf("escaped recording id: status=%d body=%q", w.Code, w.Body.String())
			}
		})
	}
}

func TestAudioSocketFallsBackWithoutExtension(t *testing.T) {
	fx := newAPIRouteFixture(t, `[{"id":"recordings-write","prefix":"recordings","routes":["GET /{id}/audio"]}]`)
	p := fx.h.extensions.reg.GetExact("recording-api")
	p.Record.Enabled = false
	calls := 0
	fx.h.opts.AssistantSocket = func(http.ResponseWriter, *http.Request) { calls++ }
	w := httptest.NewRecorder()
	fx.h.ServeHTTP(w, recordingAPIRequest(http.MethodGet, "/api/v1/recordings/r1/audio", roleFull))
	if calls != 1 || fx.hits.Load() != 0 {
		t.Fatalf("assistant calls=%d extension hits=%d", calls, fx.hits.Load())
	}
}
