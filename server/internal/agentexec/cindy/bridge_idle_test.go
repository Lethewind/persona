package cindy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCindyIdleWithoutActivitySource(t *testing.T) {
	b := &cindyBridge{}
	out, err := b.request(t.Context(), "runtime.check_idle", []byte("{}"))
	reply, ok := out.(map[string]bool)
	if err != nil || !ok || reply["idle"] {
		t.Fatalf("unverifiable bridge: %v %v", out, err)
	}
}

func TestCindyIdleRequiresExplicitNativeFlags(t *testing.T) {
	for _, tc := range []struct {
		live, pending string
		idle          bool
	}{
		{"[]", "[]", true}, {"null", "[]", false},
		{`[{"sessionId":"s","isTurnRunning":false}]`, "[]", true},
		{`[{"sessionId":"s","isTurnRunning":true}]`, "[]", false},
		{`[{"sessionId":"s"}]`, "[]", false},
		{`[{"sessionId":"s","isTurnRunning":false}]`, "[{}]", false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/runtime/sessions":
				io.WriteString(w, tc.live)
			case "/api/interactions/pending":
				io.WriteString(w, tc.pending)
			default:
				http.NotFound(w, r)
			}
		}))
		b := &cindyBridge{ep: &cindyEndpoint{BaseURL: srv.URL, Token: "fixture"}, http: srv.Client()}
		got := b.checkIdle(t.Context())
		srv.Close()
		if got != tc.idle {
			t.Errorf("%s %s: idle %t", tc.live, tc.pending, got)
		}
	}
}
