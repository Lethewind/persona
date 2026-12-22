package setuproutestest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

func SessionPeer(t *testing.T, request func(context.Context, string, json.RawMessage) (any, error)) *rpc.Peer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide, nodeSide := rpc.New("h", h2nW), rpc.New("n", n2hW)
	nodeSide.OnRequest = request
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
	return hubSide
}

func CheckPrivatePermissions(t *testing.T, mux http.Handler, callsForNode func() ([]string, []string), roleFull string, denied ...string) {
	t.Helper()
	post := func(role, sid, body string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/m1/"+sid+"/focus", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Test-Role", role)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%q %q: got %d, want %d", role, sid, w.Code, want)
		}
	}
	const status = `{"action":"status"}`
	for _, role := range denied {
		post(role, "s1", status, http.StatusForbidden)
		post(role, "s1", `{"action":"release-once","id":"m","revision":"1"}`, http.StatusForbidden)
	}
	post(roleFull, "pane:123", status, http.StatusForbidden)
	for _, bad := range []string{`{"action":"hold","revision":"0","id":"m","text":"x","owner_input":true}`, `{"action":"status","session_id":"s2"}`, `{"action":"release-once","id":"m"}`, `{"action":"cancel","revision":1,"id":"m"}`, `{"action":"unknown"}`} {
		post(roleFull, "s1", bad, http.StatusBadRequest)
	}
	if calls, _ := callsForNode(); len(calls) != 0 {
		t.Fatal("rejected request reached node", calls)
	}
	post(roleFull, "s1", status, http.StatusOK)
	if calls, _ := callsForNode(); len(calls) != 1 || calls[0] != "session.focus" {
		t.Fatal(calls)
	}
}
