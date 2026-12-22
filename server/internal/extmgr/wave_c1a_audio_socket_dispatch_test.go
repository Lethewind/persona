package extmgr

// Wave C1a dispatch-priority golden for the recording audio WebSocket at the manager boundary. The upcoming extension
// cutover changes how the manager delegates these sockets by method and path; this pins the ordering ServeHTTP relies
// on today: the audio route is recognised as an assistant socket (so it skips the readiness/serving gate), identity is
// enforced first, and only an authenticated full-principal request reaches Options.AssistantSocket. The byte-level
// frame contract is locked in internal/modules/recording; here only the relay boundary is.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

func waveC1aAudioReq(role string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/recordings/r1/audio?at=0", nil)
	if role != "" {
		req.Header.Set(extwire.HeaderRole, role)
	}
	return req
}

func TestWaveC1aAudioSocketIdentityBeforeDelegation(t *testing.T) {
	h := newTestManager(t)
	delegated := false
	h.opts.AssistantSocket = func(http.ResponseWriter, *http.Request) { delegated = true }

	// No hub principal: rejected 403 and the assistant socket is never invoked, even though sockets skip readiness.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, waveC1aAudioReq(""))
	if w.Code != http.StatusForbidden || delegated {
		t.Fatalf("no role: status=%d delegated=%v, want 403/no delegation; body=%q", w.Code, delegated, w.Body.String())
	}

	// A guest principal is likewise refused.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, waveC1aAudioReq("guest"))
	if w.Code != http.StatusForbidden || delegated {
		t.Fatalf("guest role: status=%d delegated=%v, want 403/no delegation", w.Code, delegated)
	}

	// A full principal with no assistant wired is a consistent 404 (not a panic / 200).
	h.opts.AssistantSocket = nil
	w = httptest.NewRecorder()
	h.ServeHTTP(w, waveC1aAudioReq(roleFull))
	if w.Code != http.StatusNotFound {
		t.Fatalf("full role without assistant: status=%d, want 404; body=%q", w.Code, w.Body.String())
	}
}

// The method sensitivity of the classifier is the crux of per-method delegation: GET audio upgrades (socket), while
// the PUT gap upload is an ordinary bounded request and the collection path is not a socket.
func TestWaveC1aAudioSocketClassifierMethodSensitive(t *testing.T) {
	cases := []struct {
		method string
		path   string
		want   bool
	}{
		{http.MethodGet, "/api/v1/recordings/r1/audio", true},
		{http.MethodGet, "/api/v1/recordings/r%2F1/audio", true},
		{http.MethodGet, "/api/v1/recordings/r/1/audio", false},
		{http.MethodGet, "/api/v1/recordings/%2e%2e/audio", false},
		{http.MethodGet, "/api/v1/recordings/r1/audio?at=1", true},
		{http.MethodPut, "/api/v1/recordings/r1/audio", false},
		{http.MethodGet, "/api/v1/recordings/r1", false},
		{http.MethodGet, "/api/v1/recordings", false},
		{http.MethodPost, "/api/v1/recordings/r1/audio/complete", false},
	}
	for _, tc := range cases {
		got := isAssistantSocket(httptest.NewRequest(tc.method, tc.path, nil))
		if got != tc.want {
			t.Errorf("%s %s classified socket=%v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}
