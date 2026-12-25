package extmgr

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// The apps' Sentry SDK envelopes: only the user's own full devices may send them; while no backend is configured
// the route answers that it is off and the feature is not offered; while one is, the feature is offered, an envelope
// is forwarded, a body that is not one is refused, and the backend's failures and 429s reach the page.
func TestSDKEnvelope(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	envelope := "{\"dsn\":\"https://web@persona.invalid/1\"}\n{\"type\":\"event\"}\n{\"message\":\"x\"}\n"
	t.Setenv("PERSONA_SENTRY_DSN", "")
	for _, name := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_SDK_DISABLED"} {
		t.Setenv(name, "")
	}
	configure := func(dsn string) {
		t.Helper()
		if run := telemetry.Start("persona-manager", "v1", map[string]string{"PERSONA_SENTRY_DSN": dsn}, nil, t.Logf); run != nil {
			run.Stop() // no OTLP is configured: only the backend for the envelopes is
			t.Fatal("telemetry started without an OTLP endpoint")
		}
	}
	t.Cleanup(func() { configure("") })

	if code, _ := call(t, mux, "POST", "/api/v1/telemetry/envelope", deviceToken("watch", roleAnswer), envelope); code != http.StatusForbidden {
		t.Fatalf("an answer-only device: %d", code)
	}
	if code, out := call(t, mux, "POST", "/api/v1/telemetry/envelope", h.cfg.Token, envelope); code != 200 || out["enabled"] != false {
		t.Fatalf("no backend: %d %v", code, out)
	}
	if containsStr(h.features(), telemetrySDKFeature) {
		t.Fatal("the feature without a backend")
	}

	var forwarded atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusOK)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" &&
			(r.UserAgent() == "persona-ports" || r.UserAgent() == compat.PortProbeAgent) {
			http.NotFound(w, r) // a Persona node on this machine probing the port (localport/probe.go), not a forward
			return
		}
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "persona.invalid") || r.Header.Get("X-Sentry-Auth") == "" {
			t.Errorf("forwarded with the page's dsn or no key: %q", b)
		}
		forwarded.Add(1)
		if status.Load() == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "12")
			w.Header().Set("X-Sentry-Rate-Limits", "12::organization")
		}
		w.WriteHeader(int(status.Load()))
	}))
	defer backend.Close()
	for _, ua := range []string{"persona-ports", compat.PortProbeAgent} {
		probe, err := http.NewRequest(http.MethodGet, backend.URL+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		probe.Header.Set("User-Agent", ua)
		res, err := backend.Client().Do(probe)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusNotFound || forwarded.Load() != 0 {
			t.Fatalf("port probe %q: HTTP %d, forwarded %d", ua, res.StatusCode, forwarded.Load())
		}
	}
	configure(strings.Replace(backend.URL, "://", "://key1@", 1) + "/3")
	if !containsStr(h.features(), telemetrySDKFeature) {
		t.Fatalf("no feature with a backend: %v", h.features())
	}
	if code, out := call(t, mux, "POST", "/api/v1/telemetry/envelope", h.cfg.Token, envelope); code != 200 || out["enabled"] != true ||
		forwarded.Load() != 1 {
		t.Fatalf("forwarded: %d %v, %d", code, out, forwarded.Load())
	}
	if code, _ := call(t, mux, "POST", "/api/v1/telemetry/envelope", h.cfg.Token, "not an envelope"); code != http.StatusBadRequest {
		t.Fatalf("not an envelope: %d", code)
	}
	if code, _ := call(t, mux, "POST", "/api/v1/telemetry/envelope", h.cfg.Token, "{}\n{\"type\":\"event\"}\n"+
		strings.Repeat("x", telemetry.EnvelopeSentMost)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too big: %d", code)
	}
	// #38076: only a body over the limit is "too big"; one cut short may go again, and an app that left while
	// sending it (its request's context ends mid-body, as the server's does when the connection closes) is told apart
	cutShort := func(leaves bool) int {
		ctx, leave := context.WithCancel(context.Background())
		defer leave()
		broken := iotest.ErrReader(io.ErrUnexpectedEOF)
		if leaves {
			broken = readerFunc(func([]byte) (int, error) { leave(); return 0, io.ErrUnexpectedEOF })
		}
		body := io.MultiReader(strings.NewReader("{}\n{\"type\":\"event\"}\n"), broken)
		req := httptest.NewRequest("POST", "/api/v1/telemetry/envelope", body).WithContext(ctx)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := cutShort(false); code != http.StatusRequestTimeout {
		t.Fatalf("a body cut short: %d", code)
	}
	if code := cutShort(true); code != apierr.StatusClientClosedRequest {
		t.Fatalf("an app that left: %d", code)
	}
	// sentry-cocoa sends gzip
	zipped := func(s string) string {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		_, _ = z.Write([]byte(s))
		_ = z.Close()
		return b.String()
	}
	post := func(body, encoding string) int {
		req := httptest.NewRequest("POST", "/api/v1/telemetry/envelope", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
		req.Header.Set("Content-Encoding", encoding)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post(zipped(envelope), "gzip"); code != 200 || forwarded.Load() != 2 {
		t.Fatalf("gzip: %d, %d forwarded", code, forwarded.Load())
	}
	if code := post(zipped("{}\n{\"type\":\"event\"}\n"+strings.Repeat("x", telemetry.EnvelopeMost)), "gzip"); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("gzip too big once decompressed: %d", code)
	}
	if code := post("not gzip", "gzip"); code != http.StatusBadRequest {
		t.Fatalf("broken gzip: %d", code)
	}
	if code := post(envelope, "br"); code != http.StatusUnsupportedMediaType {
		t.Fatalf("another encoding: %d", code)
	}
	status.Store(http.StatusInternalServerError)
	if code, _ := call(t, mux, "POST", "/api/v1/telemetry/envelope", h.cfg.Token, envelope); code != http.StatusBadGateway {
		t.Fatalf("the backend failing: %d", code)
	}
	status.Store(http.StatusForbidden) // a refusal for good, never passed on as the app's own 403
	if code, _ := call(t, mux, "POST", "/api/v1/telemetry/envelope", h.cfg.Token, envelope); code != http.StatusUnprocessableEntity {
		t.Fatalf("the backend refusing: %d", code)
	}
	status.Store(http.StatusTooManyRequests)
	req := httptest.NewRequest("POST", "/api/v1/telemetry/envelope", strings.NewReader(envelope))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "12" ||
		rec.Header().Get("X-Sentry-Rate-Limits") != "12::organization" {
		t.Fatalf("the backend's 429: %d %v", rec.Code, rec.Header())
	}
}

// A device sends at most sdkEnvelopesPerMin envelopes and sdkEnvelopeBytesMin bytes a minute; then it waits for the
// next minute, and another device does not.
func TestSDKEnvelopeBudget(t *testing.T) {
	var b sdkEnvelopeBudget
	at := time.Unix(600, 0).Add(15 * time.Second)
	for i := range sdkEnvelopesPerMin {
		if wait := b.take("hub/a", 10, at); wait != 0 {
			t.Fatalf("envelope %d waits %d", i, wait)
		}
	}
	if wait := b.take("hub/a", 10, at); wait != 45 {
		t.Fatalf("one too many: waits %d, want 45", wait)
	}
	if wait := b.take("hub/b", sdkEnvelopeBytesMin, at); wait != 0 {
		t.Fatalf("another device: waits %d", wait)
	}
	if wait := b.take("hub/b", 1, at); wait == 0 {
		t.Fatal("over the bytes of a minute")
	}
	if wait := b.take("hub/a", 10, at.Add(time.Minute)); wait != 0 {
		t.Fatalf("the next minute: waits %d", wait)
	}
}

// readerFunc is a Read of its own, for a body that fails a particular way.
type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
