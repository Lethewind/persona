package telemetry

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A DSN names the backend's envelope endpoint, with any path before the project, and the key; anything else is none.
func TestTunnelOf(t *testing.T) {
	for dsn, want := range map[string]string{
		"https://abc@errors.example.com/7":     "https://errors.example.com/api/7/envelope/",
		"http://abc@errors.example.com:7180/1": "http://errors.example.com:7180/api/1/envelope/",
		"https://abc@example.com/sentry/12/":   "https://example.com/sentry/api/12/envelope/",
		" https://abc:secret@example.com/3 ":   "https://example.com/api/3/envelope/",
		"https://example.com/7":                "",
		"https://abc@example.com/project":      "",
		"https://abc@example.com/":             "",
		"ftp://abc@example.com/7":              "",
		"https://abc@example.com/7?x=1":        "",
		"":                                     "",
		"not a dsn":                            "",
		"https://abc@example.com/7#fragment":   "",
		"https://abc@/7":                       "",
	} {
		got := tunnelOf(dsn)
		if want == "" {
			if got != nil {
				t.Errorf("%q: %q, want none", dsn, got.url)
			}
			continue
		}
		if got == nil || got.url != want || !strings.HasSuffix(got.auth, "sentry_key=abc") {
			t.Errorf("%q: %+v, want %s", dsn, got, want)
		}
	}
}

const envelopeIn = `{"event_id":"9ec79c33ec9942ab8353589fcb2e04dc","dsn":"https://web@persona.invalid/1","sent_at":"2026-12-19T00:00:00Z"}
{"type":"event","length":20}
{"message":"broken"}
{"type":"feedback"}
{"message":"x"}
{"type":"attachment","length":5,"filename":"a.txt"}
hello
{"type":"span"}
{"items":[]}
{"type":"log"}
{"items":[]}
{"type":"trace_metric"}
{"items":[]}
{"type":"replay_event"}
{"replay_id":"r1"}
{"type":"replay_recording","length":19}
{"segment_id":0}
[]
{"type":"replay_video","length":4}
PACK
`

// Only the item types the page sends are kept, whether or not an item says its length; the header loses its dsn.
func TestFilterEnvelope(t *testing.T) {
	out, kept, err := filterEnvelope([]byte(envelopeIn))
	if err != nil || kept != 6 {
		t.Fatalf("%d kept, %v", kept, err)
	}
	want := `{"event_id":"9ec79c33ec9942ab8353589fcb2e04dc","sent_at":"2026-12-19T00:00:00Z"}
{"type":"event","length":20}
{"message":"broken"}
{"type":"span"}
{"items":[]}
{"type":"trace_metric"}
{"items":[]}
{"type":"replay_event"}
{"replay_id":"r1"}
{"type":"replay_recording","length":19}
{"segment_id":0}
[]
{"type":"replay_video","length":4}
PACK
`
	if string(out) != want {
		t.Fatalf("got\n%s\nwant\n%s", out, want)
	}
	// the last item without a newline after it
	if _, kept, err := filterEnvelope([]byte("{}\n{\"type\":\"event\",\"length\":2}\n{}")); err != nil || kept != 1 {
		t.Fatalf("no final newline: %d %v", kept, err)
	}
	for name, body := range map[string]string{
		"empty":              "",
		"not JSON":           "dsn\n{\"type\":\"event\"}\n{}\n",
		"a header array":     "[]\n",
		"an item untyped":    "{}\n{\"length\":2}\n{}\n",
		"a length too long":  "{}\n{\"type\":\"event\",\"length\":99}\n{}\n",
		"a length too short": "{}\n{\"type\":\"event\",\"length\":1}\n{}\n",
		"a negative length":  "{}\n{\"type\":\"event\",\"length\":-1}\n{}\n",
		"too many items":     "{}\n" + strings.Repeat("{\"type\":\"client_report\"}\n{}\n", EnvelopeItemsMost+1),
		"too big":            "{}\n{\"type\":\"event\"}\n" + strings.Repeat("x", EnvelopeMost),
	} {
		if _, _, err := filterEnvelope([]byte(body)); !errors.Is(err, ErrBadEnvelope) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Forwarding: to the configured backend with its key and without the page's dsn; its 429 and rate limits come back;
// an envelope with nothing left is not sent; nothing is forwarded while no backend is configured.
func TestForwardEnvelope(t *testing.T) {
	ctx := context.Background()
	sdkTunnel.Store(nil)
	t.Cleanup(func() { sdkTunnel.Store(nil) })
	if _, _, err := ForwardEnvelope(ctx, []byte(envelopeIn)); !errors.Is(err, ErrEnvelopesOff) {
		t.Fatalf("off: %v", err)
	}

	var got []string
	zipped := 0
	answer := http.StatusOK
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			z, err := gzip.NewReader(r.Body)
			if err != nil {
				t.Errorf("gzip: %v", err)
				return
			}
			body = z
			zipped++
		}
		b, _ := io.ReadAll(body)
		got = append(got, r.URL.Path+" "+r.Header.Get("X-Sentry-Auth")+" "+r.Header.Get("Content-Type")+"\n"+string(b))
		if answer == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "30")
			w.Header().Set("X-Sentry-Rate-Limits", "30:transaction:organization")
			w.Header().Set("X-Other", "not passed on")
		}
		w.WriteHeader(answer)
	}))
	defer backend.Close()
	configureTunnel(newSettings(map[string]string{envSentryDSN: strings.Replace(backend.URL, "://", "://key1@", 1) + "/7"},
		func(string) string { return "" }))
	if !EnvelopesOn() {
		t.Fatal("not on with a DSN")
	}

	status, _, err := ForwardEnvelope(ctx, []byte(envelopeIn))
	if err != nil || status != http.StatusOK || len(got) != 1 {
		t.Fatalf("%d %v %d", status, err, len(got))
	}
	if !strings.HasPrefix(got[0], "/api/7/envelope/ Sentry sentry_version=7, sentry_client=persona-tunnel/1, sentry_key=key1 application/x-sentry-envelope\n") ||
		strings.Contains(got[0], "persona.invalid") || strings.Contains(got[0], "feedback") || strings.Contains(got[0], "hello") ||
		!strings.Contains(got[0], `{"type":"replay_recording","length":19}`) {
		t.Fatalf("forwarded: %s", got[0])
	}

	answer = http.StatusTooManyRequests
	if status, back, err := ForwardEnvelope(ctx, []byte(envelopeIn)); err != nil || status != 429 ||
		back.Get("Retry-After") != "30" || back.Get("X-Sentry-Rate-Limits") != "30:transaction:organization" || len(back) != 2 {
		t.Fatalf("429: %d %v %v", status, back, err)
	}

	if status, _, err := ForwardEnvelope(ctx, []byte("{}\n{\"type\":\"feedback\"}\n{}\n")); err != nil || status != 200 || len(got) != 2 {
		t.Fatalf("nothing left: %d %v, %d sent", status, err, len(got))
	}
	if _, _, err := ForwardEnvelope(ctx, []byte("not an envelope")); !errors.Is(err, ErrBadEnvelope) {
		t.Fatalf("bad: %v", err)
	}

	// a big envelope (a first replay segment) goes gzipped, and arrives whole
	answer = http.StatusOK
	recording := `{"segment_id":0}` + "\n[" + strings.Repeat(`{"type":3,"data":{}},`, 8000) + `{"type":3,"data":{}}]`
	big := fmt.Sprintf("{}\n{\"type\":\"replay_recording\",\"length\":%d}\n%s\n", len(recording), recording)
	if status, _, err := ForwardEnvelope(ctx, []byte(big)); err != nil || status != 200 || zipped != 1 || !strings.HasSuffix(got[len(got)-1], recording+"\n") {
		t.Fatalf("big: %d %v, %d zipped", status, err, zipped)
	}

	configureTunnel(newSettings(nil, func(string) string { return "" }))
	if EnvelopesOn() {
		t.Fatal("still on without a DSN")
	}
}
