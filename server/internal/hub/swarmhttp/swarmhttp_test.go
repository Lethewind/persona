package swarmhttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/hub/swarmhttp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestServeSuccessAndQueryForwarding(t *testing.T) {
	var gotMethod string
	var gotReq proto.SwarmRequest
	call := func(_ context.Context, method string, params, out any) error {
		gotMethod = method
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &gotReq); err != nil {
			return err
		}
		b := out.(*proto.SwarmBoard)
		*b = proto.SwarmBoard{
			Present:   true,
			Active:    true,
			SessionID: wireids.SessionID("agy2-coord"),
			LatestSeq: 5,
			Members: []proto.SwarmMember{
				{Name: "coordinator", Role: "coordinator", State: "waiting", SessionID: wireids.SessionID("agy2-coord")},
				{Name: "worker-a", Role: "worker", State: "working", SessionID: wireids.SessionID("agy2-worker-a")},
				{Name: "worker-b", Role: "worker", State: "stopped"},
			},
			Messages: []proto.SwarmMessage{{Seq: 5, Agent: "worker-a", Text: "hi", Time: "2026-12-17 01:53:16"}},
		}
		return nil
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/agy2-coord/swarm?since_seq=2&limit=50&summary=0", nil)
	rec := httptest.NewRecorder()
	swarmhttp.Serve(rec, req, "m1", "agy2-coord", call, func(w http.ResponseWriter, _ *http.Request, err error) {
		apierr.Call(w, err)
	})

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	if gotMethod != proto.MethodSessionSwarm {
		t.Fatalf("method = %q, want %q", gotMethod, proto.MethodSessionSwarm)
	}
	if gotReq.SessionID != "agy2-coord" || gotReq.SinceSeq != 2 || gotReq.Limit == nil || *gotReq.Limit != 50 || gotReq.Summary {
		t.Fatalf("forwarded req = %+v", gotReq)
	}
	var resp proto.SwarmBoard
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Present || resp.MachineID != "m1" || resp.SessionID != "agy2-coord" {
		t.Fatalf("resp = %+v", resp)
	}
	if resp.Members[1].MachineID != "m1" || resp.Members[2].MachineID != "" {
		t.Fatalf("unexpected member machine stamping: %+v", resp.Members)
	}
}

func TestServeValidationAndErrorMapping(t *testing.T) {
	called := false
	neverCall := func(_ context.Context, _ string, _, _ any) error {
		called = true
		return nil
	}
	onErr := func(w http.ResponseWriter, _ *http.Request, err error) {
		apierr.Call(w, err)
	}

	t.Run("bad query returns 400 without RPC", func(t *testing.T) {
		for _, rawURL := range []string{
			"/api/v1/sessions/m1/s1/swarm?since_seq=-1",
			"/api/v1/sessions/m1/s1/swarm?limit=abc",
			"/api/v1/sessions/m1/s1/swarm?summary=maybe",
		} {
			called = false
			rec := httptest.NewRecorder()
			swarmhttp.Serve(rec, httptest.NewRequest(http.MethodGet, rawURL, nil), "m1", "s1", neverCall, onErr)
			if rec.Code != http.StatusBadRequest || called {
				t.Fatalf("%s: code=%d called=%v", rawURL, rec.Code, called)
			}
		}
	})

	t.Run("invalid session id returns 400", func(t *testing.T) {
		for _, bad := range []string{"", "..", "a/b", "a b"} {
			called = false
			rec := httptest.NewRecorder()
			swarmhttp.Serve(rec, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/x/swarm", nil), "m1", bad, neverCall, onErr)
			if rec.Code != http.StatusBadRequest || called {
				t.Fatalf("bad=%q: code=%d called=%v", bad, rec.Code, called)
			}
		}
	})

	t.Run("legacy node unknown method maps to 501 unsupported", func(t *testing.T) {
		for _, err := range []error{
			&rpc.Error{Message: "unknown method session.swarm"},
			errors.New("unknown method: session.swarm"),
			&rpc.Error{Code: "unknown_method", Message: "nope"},
		} {
			rec := httptest.NewRecorder()
			swarmhttp.Serve(rec, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/s1/swarm", nil), "m1", "s1",
				func(_ context.Context, _ string, _, _ any) error { return err }, onErr)
			if rec.Code != http.StatusNotImplemented {
				t.Fatalf("err=%v: status=%d, want 501; body=%s", err, rec.Code, rec.Body.String())
			}
			var body map[string]any
			if jerr := json.Unmarshal(rec.Body.Bytes(), &body); jerr != nil || body["code"] != swarmhttp.CodeUnsupported {
				t.Fatalf("err=%v: body=%s", err, rec.Body.String())
			}
		}
	})

	t.Run("not_found offline and deleted map cleanly", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
			want int
		}{
			{"invalid_request", &rpc.Error{Code: "invalid_request", Message: "bad"}, http.StatusBadRequest},
			{"not_found", &rpc.Error{Code: proto.CodeNotFound, Message: "missing"}, http.StatusNotFound},
			{"offline", apierr.ErrOffline, http.StatusServiceUnavailable},
			{"deleted", &rpc.Error{Code: "conversation_deleted", Message: "gone"}, http.StatusGone},
		} {
			rec := httptest.NewRecorder()
			swarmhttp.Serve(rec, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/m1/s1/swarm", nil), "m1", "s1",
				func(_ context.Context, _ string, _, _ any) error { return tc.err }, onErr)
			if rec.Code != tc.want {
				t.Fatalf("%s: status=%d want=%d body=%s", tc.name, rec.Code, tc.want, rec.Body.String())
			}
		}
	})
}
