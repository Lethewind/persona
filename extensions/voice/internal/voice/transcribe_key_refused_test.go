package voice

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	extwire "github.com/nwverse/persona/sdk/go/wire"
)

// When the transcription upstream rejects WebSocket handshakes with HTTP 401 or 403, dialUpstream returns
// an upstreamError with codeUpstreamForbidden. keyRefused must recognize it so live transcription fails
// immediately with upstream_forbidden instead of retrying across reconnect backoff or spawning a fallback
// third verbatim slot.
func TestLiveTranscriptionFailsImmediatelyWhenKeyRefused(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			trFast(t)

			var dials atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				dials.Add(1)
				http.Error(w, `{"error":{"message":"invalid api key"}}`, status)
			}))
			t.Cleanup(up.Close)

			id := "test-key-refused"
			srv := bareTrPlugin(t, Config{
				Providers: []Provider{{
					ID:           id,
					URL:          "ws" + strings.TrimPrefix(up.URL, "http") + "/v1/live",
					Dialect:      DialectLive,
					Key:          "bad-key",
					DefaultModel: "m1",
				}},
				Default: id + "/m1",
			})

			tc := startTr(t, srv, extwire.TranscriptionFrame{
				Type: extwire.TFStart,
				Mode: extwire.TranscriptionLive,
			})
			select {
			case <-tc.closed:
			case <-time.After(5 * time.Second):
				t.Fatal("live transcription job did not close after HTTP 401/403 key refusal")
			}

			tc.mu.Lock()
			got := append([]extwire.TranscriptionFrame(nil), tc.got...)
			tc.mu.Unlock()

			var fatalErr *extwire.TranscriptionFrame
			for i := range got {
				if got[i].Type == extwire.TFError && got[i].Fatal {
					fatalErr = &got[i]
					break
				}
			}
			if fatalErr == nil || fatalErr.Code != codeUpstreamForbidden {
				t.Fatalf("expected fatal %q error frame, got %+v", codeUpstreamForbidden, got)
			}
			// Initial startup opens at most 3 sessions (1 caption + 2 verbatim); a refused key must not
			// retry or open a third verbatim fallback slot.
			if n := dials.Load(); n > 3 {
				t.Fatalf("upstream dialed %d times on HTTP %d key refusal, want <= 3 (no retries)", n, status)
			}
			if !keyRefused(dialError(errors.New("handshake failed"), &http.Response{StatusCode: status})) {
				t.Fatalf("keyRefused(HTTP %d dialError) = false, want true", status)
			}
			if keyRefused(dialError(errors.New("handshake failed"), &http.Response{StatusCode: http.StatusServiceUnavailable})) {
				t.Fatalf("keyRefused(HTTP 503 dialError) = true, want false")
			}
		})
	}
}
