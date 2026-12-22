package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestConformance(t *testing.T) {
	exttest.Check(t, manifest, exttest.Serve(t, newApp(t.Logf).program()))
}

func TestParseDSN(t *testing.T) {
	d, err := ParseDSN("https://abc123@o1.ingest.sentry.io/42", false)
	if err != nil || d.PublicKey != "abc123" || d.Host != "o1.ingest.sentry.io" || d.Project != "42" ||
		d.EnvelopeURL() != "https://o1.ingest.sentry.io/api/42/envelope/" || strings.Contains(d.String(), "abc123") {
		t.Fatalf("%+v %v", d, err)
	}
	d, err = ParseDSN("https://key@errors.example.com/sentry/7", false)
	if err != nil || d.EnvelopeURL() != "https://errors.example.com/sentry/api/7/envelope/" {
		t.Fatalf("a path before the project: %+v %v", d, err)
	}
	for _, bad := range []string{"", "http://k@o1.ingest.sentry.io/1", "https://o1.ingest.sentry.io/1", "https://k@o1.ingest.sentry.io/x"} {
		if _, err := ParseDSN(bad, false); err == nil {
			t.Errorf("taken: %q", bad)
		}
	}
	// http only with allow_http (a self-hosted instance on a trusted network)
	if _, err := ParseDSN("http://k@errors.example.example:9000/3", false); err == nil || !strings.Contains(err.Error(), "allow_http") {
		t.Errorf("http without allow_http: %v", err)
	}
	d, err = ParseDSN("http://k@errors.example.example:9000/3", true)
	if err != nil || d.EnvelopeURL() != "http://errors.example.example:9000/api/3/envelope/" {
		t.Fatalf("http with allow_http: %+v %v", d, err)
	}
	if _, err := ParseDSN("ftp://k@errors.example.example/3", true); err == nil {
		t.Error("only http and https")
	}
}

func sample() wire.ErrorReport {
	return wire.ErrorReport{ID: "r1", Source: "android", Kind: "crash", Level: "fatal", Time: "2026-11-06T09:00:00Z",
		Release: "1.4.0", Build: "512", OS: "android", OSVersion: "16", DeviceModel: "Pixel 9", Message: "IllegalStateException: boom",
		Exceptions: []wire.ErrorException{
			{Type: "java.lang.RuntimeException", Value: "wrapped", Frames: []wire.ErrorFrame{{Function: "outer", Module: "persona.App", InApp: true}}},
			{Type: "java.lang.IllegalStateException", Value: "boom", Frames: []wire.ErrorFrame{{Function: "load", Module: "persona.Inbox", File: "Inbox.kt", Line: 88, InApp: true}}},
		},
		Breadcrumbs:    []wire.ErrorBreadcrumb{{Time: "2026-11-06T08:59:59Z", Category: "navigation", Message: "inbox"}},
		Tags:           map[string]string{"screen": "inbox", "source": "spoofed"},
		PreviousLaunch: true, Fingerprint: "fp1", Count: 3, ReceivedAt: "2026-11-06T09:01:00Z"}
}

func TestEvent(t *testing.T) {
	ev := Event(sample(), Options{Environment: "staging", Client: "persona-sentry/0.1.0"})
	raw, _ := json.Marshal(ev)
	var got struct {
		EventID     string            `json:"event_id"`
		Platform    string            `json:"platform"`
		Level       string            `json:"level"`
		Release     string            `json:"release"`
		Dist        string            `json:"dist"`
		Environment string            `json:"environment"`
		Fingerprint []string          `json:"fingerprint"`
		Tags        map[string]string `json:"tags"`
		Exception   struct {
			Values []struct {
				Type       string `json:"type"`
				Stacktrace struct {
					Frames []map[string]any `json:"frames"`
				} `json:"stacktrace"`
			} `json:"values"`
		} `json:"exception"`
		Breadcrumbs struct {
			Values []map[string]any `json:"values"`
		} `json:"breadcrumbs"`
		Contexts map[string]map[string]any `json:"contexts"`
		Extra    map[string]any            `json:"extra"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.EventID) != 32 || got.EventID != EventID(sample()) || got.Platform != "java" || got.Level != "fatal" ||
		got.Release != "persona-android@1.4.0+512" || got.Dist != "512" || got.Environment != "staging" || got.Fingerprint[0] != "fp1" {
		t.Fatalf("%s", raw)
	}
	if got.Tags["source"] != "android" || got.Tags["kind"] != "crash" || got.Tags["screen"] != "inbox" || got.Tags["previous_launch"] != "true" {
		t.Fatalf("tags: %v", got.Tags)
	}
	if len(got.Exception.Values) != 2 || got.Exception.Values[0].Type != "java.lang.IllegalStateException" ||
		got.Exception.Values[0].Stacktrace.Frames[0]["lineno"] != float64(88) {
		t.Fatalf("the innermost cause first: %s", raw)
	}
	if got.Breadcrumbs.Values[0]["timestamp"] == nil || got.Contexts["device"]["model"] != "Pixel 9" || got.Extra["count"] != float64(3) {
		t.Fatalf("%s", raw)
	}
	if strings.Contains(string(raw), "server_name") || strings.Contains(string(raw), `"user"`) {
		t.Fatalf("no host or user: %s", raw)
	}
}

// Without sdk.settings.infer_ip, Sentry (Relay) stores the sender's address, the hub's, as user.ip_address on
// javascript and cocoa events.
func TestEventInfersNoIP(t *testing.T) {
	for _, source := range wire.ErrorSources {
		r := sample()
		r.Source = source
		raw, _ := json.Marshal(Event(r, Options{Environment: "production", Client: "persona-sentry/0.1.1"})["sdk"])
		var got struct {
			Settings struct {
				InferIP string `json:"infer_ip"`
			} `json:"settings"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.Settings.InferIP != "never" {
			t.Errorf("%s: sdk without infer_ip never: %s", source, raw)
		}
	}
}

func TestLimitedUntil(t *testing.T) {
	now := time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC)
	resp := &http.Response{StatusCode: 200, Header: http.Header{"X-Sentry-Rate-Limits": {"60:transaction:key, 120:error;default:organization"}}}
	if u, ok := limitedUntil(resp, now); !ok || !u.Equal(now.Add(120*time.Second)) {
		t.Fatalf("%v %v", u, ok)
	}
	resp = &http.Response{StatusCode: 200, Header: http.Header{"X-Sentry-Rate-Limits": {"60:transaction:key"}}}
	if _, ok := limitedUntil(resp, now); ok {
		t.Fatal("transactions only")
	}
	resp = &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"30"}}}
	if u, ok := limitedUntil(resp, now); !ok || !u.Equal(now.Add(30*time.Second)) {
		t.Fatalf("%v %v", u, ok)
	}
}

// fakeSentry is a Sentry project's envelope endpoint: it keeps what it was sent.
type fakeSentry struct {
	mu        sync.Mutex
	envelopes [][]byte
	auth      []string
	status    int
}

func (f *fakeSentry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path != "/api/42/envelope/" || r.Header.Get("Content-Type") != "application/x-sentry-envelope" {
		w.WriteHeader(400)
		return
	}
	f.envelopes = append(f.envelopes, body)
	f.auth = append(f.auth, r.Header.Get("X-Sentry-Auth"))
	if f.status != 0 {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(f.status)
		return
	}
	_, _ = w.Write([]byte(`{"id":"x"}`))
}

func (f *fakeSentry) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.envelopes) }

func testApp(t *testing.T, srv *httptest.Server, cfg Config) *app {
	a := newApp(t.Logf)
	a.client = srv.Client()
	dsn, err := ParseDSN(strings.Replace(strings.Replace(srv.URL, "https://", "https://pubkey@", 1), "http://", "http://pubkey@", 1)+"/42", cfg.AllowHTTP)
	if err != nil {
		t.Fatal(err)
	}
	a.configure(dsn, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go a.run(ctx)
	return a
}

func deliver(t *testing.T, a *app, reports ...wire.ErrorReport) {
	raw, _ := json.Marshal(wire.ErrorReportsDeliver{Contribution: "sentry", Reports: reports})
	if _, err := a.errorReports(context.Background(), "deliver", raw); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func TestForwards(t *testing.T) {
	f := &fakeSentry{}
	srv := httptest.NewTLSServer(f)
	defer srv.Close()
	off := false
	a := testApp(t, srv, Config{Environment: "staging", IncludeLogLines: &off})
	logLine := wire.ErrorReport{ID: "l1", Source: "hub", Kind: "log", Level: "error", Time: "2026-11-06T09:00:00Z", Message: "x failed"}
	deliver(t, a, sample(), logLine)
	waitFor(t, func() bool { return f.count() == 1 })
	time.Sleep(50 * time.Millisecond)
	if f.count() != 1 {
		t.Fatal("log lines are off")
	}
	f.mu.Lock()
	env, auth := f.envelopes[0], f.auth[0]
	f.mu.Unlock()
	if !strings.Contains(auth, "sentry_key=pubkey") || !strings.Contains(auth, "sentry_version=7") {
		t.Fatalf("auth: %s", auth)
	}
	sc := bufio.NewScanner(bytes.NewReader(env))
	var lines []string
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if len(lines) != 3 || !strings.Contains(lines[0], EventID(sample())) || strings.Contains(lines[0], "pubkey") ||
		!strings.Contains(lines[1], `"type":"event"`) || !strings.Contains(lines[2], `"environment":"staging"`) {
		t.Fatalf("envelope: %q", lines)
	}
}

func TestSentryRateLimit(t *testing.T) {
	f := &fakeSentry{status: 429}
	srv := httptest.NewTLSServer(f)
	defer srv.Close()
	a := testApp(t, srv, Config{})
	r1, r2 := sample(), sample()
	r2.ID = "r2"
	deliver(t, a, r1)
	waitFor(t, func() bool { return f.count() == 1 })
	deliver(t, a, r2)
	waitFor(t, func() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.dropped == 2 })
	if f.count() != 1 {
		t.Fatal("waits out Retry-After without sending")
	}
}

func TestSampleRate(t *testing.T) {
	f := &fakeSentry{}
	srv := httptest.NewTLSServer(f)
	defer srv.Close()
	zero := 0.0
	a := testApp(t, srv, Config{SampleRate: &zero})
	deliver(t, a, sample())
	time.Sleep(50 * time.Millisecond)
	if f.count() != 0 {
		t.Fatal("sample rate 0 sends nothing")
	}
}

// A self-hosted instance over plain http, with allow_http on: the same envelope; init refuses it with the setting off.
func TestHTTPDSN(t *testing.T) {
	f := &fakeSentry{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a := testApp(t, srv, Config{AllowHTTP: true})
	deliver(t, a, sample())
	waitFor(t, func() bool { return f.count() == 1 })
	f.mu.Lock()
	auth := f.auth[0]
	f.mu.Unlock()
	if !strings.Contains(auth, "sentry_key=pubkey") {
		t.Fatalf("auth: %s", auth)
	}

	dsn := strings.Replace(srv.URL, "http://", "http://pubkey@", 1) + "/42"
	for _, c := range []struct {
		cfg string
		ok  bool
	}{{`{}`, false}, {`{"allow_http": true}`, true}} {
		in := &ext.Init{}
		in.Secrets = map[string]string{"dsn": dsn}
		in.InitializeParams.Config = json.RawMessage(c.cfg)
		_, err := newApp(t.Logf).init(context.Background(), in, nil)
		if (err == nil) != c.ok {
			t.Errorf("config %s: %v", c.cfg, err)
		}
	}
}

// Every source the hub reports from has Sentry's platform for its frames: a node's are Go, like the hub's.
func TestNativeFramesAndImages(t *testing.T) {
	r := sample()
	r.Source = "ios"
	r.Exceptions = []wire.ErrorException{{Type: "EXC_BAD_ACCESS (SIGSEGV)", Frames: []wire.ErrorFrame{
		{Function: "UIKitCore + 50", Module: "UIKitCore", Address: "0x18a000032"},
		{Function: "Persona + 2000", Module: "Persona", InApp: true, Address: "0x1040007d0"},
		{Function: "f", Module: "m"},
	}}}
	r.Images = []wire.ErrorImage{
		{Name: "Persona", Uuid: "0a1b2c3d-0000-4000-8000-000000000002", Address: "0x104000000", Size: 4096, Arch: "arm64"},
		{Uuid: "0a1b2c3d-0000-4000-8000-000000000005", Address: "0x18a000000"},
	}
	raw, _ := json.Marshal(Event(r, Options{Environment: "production", Client: "persona-sentry/0.1.6"}))
	var got struct {
		Exception struct {
			Values []struct {
				Stacktrace struct {
					Frames []map[string]any `json:"frames"`
				} `json:"stacktrace"`
			} `json:"values"`
		} `json:"exception"`
		DebugMeta struct {
			Images []map[string]any `json:"images"`
		} `json:"debug_meta"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	frames := got.Exception.Values[0].Stacktrace.Frames
	if frames[1]["instruction_addr"] != "0x1040007d0" || frames[1]["package"] != "Persona" || frames[1]["function"] != "Persona + 2000" {
		t.Errorf("native frame: %v", frames[1])
	}
	if _, ok := frames[2]["instruction_addr"]; ok || frames[2]["package"] != nil {
		t.Errorf("a frame without an address stays as it was: %v", frames[2])
	}
	want := []map[string]any{
		{"type": "macho", "debug_id": "0a1b2c3d-0000-4000-8000-000000000002", "image_addr": "0x104000000",
			"image_size": float64(4096), "code_file": "Persona", "arch": "arm64"},
		{"type": "macho", "debug_id": "0a1b2c3d-0000-4000-8000-000000000005", "image_addr": "0x18a000000"},
	}
	if !reflect.DeepEqual(got.DebugMeta.Images, want) {
		t.Errorf("debug_meta images\n got %v\nwant %v", got.DebugMeta.Images, want)
	}

	// Only where the binary format is known; a report without images has no debug_meta.
	for _, source := range []string{"android", "web", "hub"} {
		other := r
		other.Source = source
		if ev := Event(other, Options{}); ev["debug_meta"] != nil {
			t.Errorf("%s: debug_meta %v", source, ev["debug_meta"])
		}
	}
	none := sample()
	none.Source = "ios"
	if ev := Event(none, Options{}); ev["debug_meta"] != nil {
		t.Errorf("no images: debug_meta %v", ev["debug_meta"])
	}
}

func TestPlatformBySource(t *testing.T) {
	for source, want := range map[string]string{"hub": "go", "manager": "go", "node": "go", "web": "javascript",
		"android": "java", "ios": "cocoa", "mac": "cocoa", "watch": "cocoa", "vision": "cocoa"} {
		if got := platforms[source]; got != want {
			t.Errorf("%s: platform %q, want %q", source, got, want)
		}
	}
}
