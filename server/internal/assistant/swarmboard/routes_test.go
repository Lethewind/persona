package swarmboard_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/swarmboard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type stubHost struct {
	valid   func(string) bool
	hidden  func(context.Context, string) bool
	resolve func(context.Context, string) (string, bool, error)
	read    func(context.Context, string, proto.SwarmRequest) (proto.SwarmBoard, error)
}

func (h stubHost) ValidConversationID(id string) bool {
	if h.valid != nil {
		return h.valid(id)
	}
	return id != "" && id != "bad..id"
}
func (h stubHost) HiddenFromExtension(ctx context.Context, id string) bool {
	return h.hidden != nil && h.hidden(ctx, id)
}
func (h stubHost) ResolveSwarmConversationMachine(ctx context.Context, id string) (string, bool, error) {
	if h.resolve != nil {
		return h.resolve(ctx, id)
	}
	return "m1", true, nil
}
func (h stubHost) ReadSwarmBoard(ctx context.Context, mid string, req proto.SwarmRequest) (proto.SwarmBoard, error) {
	if h.read != nil {
		return h.read(ctx, mid, req)
	}
	return proto.EmptySwarmBoard(string(req.SessionID)), nil
}
func (h stubHost) WriteSwarmJSON(_ context.Context, w http.ResponseWriter, _ string, value any) {
	apierr.WriteJSON(w, value)
}

func newTestMux(h swarmboard.Host) *http.ServeMux {
	mux := http.NewServeMux()
	swarmboard.RegisterRoutes(func(pattern string, fn http.HandlerFunc) { mux.HandleFunc(pattern, fn) }, h)
	return mux
}

func TestAssistantSwarmRouteSuccessAndIsolation(t *testing.T) {
	var gotMid string
	var gotReq proto.SwarmRequest
	mux := newTestMux(stubHost{
		hidden: func(_ context.Context, id string) bool { return id == "health-conv" },
		resolve: func(_ context.Context, id string) (string, bool, error) {
			switch id {
			case "coding-agent-1":
				return "", false, nil
			case "deleted-conv":
				return "", false, db.ErrConversationDeleted
			default:
				return "m-asst", true, nil
			}
		},
		read: func(_ context.Context, mid string, req proto.SwarmRequest) (proto.SwarmBoard, error) {
			gotMid, gotReq = mid, req
			if req.SessionID == "no-swarm-conv" {
				return proto.EmptySwarmBoard("no-swarm-conv"), nil
			}
			return proto.SwarmBoard{
				Present:   true,
				Active:    false,
				SessionID: req.SessionID,
				LatestSeq: 9,
				Members: []proto.SwarmMember{
					{Name: "coordinator", Role: "coordinator", State: "waiting", SessionID: req.SessionID},
					{Name: "auditor", Role: "worker", State: "stopped", SessionID: wireids.SessionID("agy2-auditor")},
				},
				Messages: []proto.SwarmMessage{{Seq: 9, Agent: "auditor", Text: "done"}},
			}, nil
		},
	})

	t.Run("owner reads active/finished swarm board", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/main-1/swarm?since_seq=3&limit=20", nil)
		req.Header.Set(assistantwire.RoleHeader, "full")
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("Cache-Control=%q", rec.Header().Get("Cache-Control"))
		}
		if gotMid != "m-asst" || gotReq.SessionID != "main-1" || gotReq.SinceSeq != 3 || gotReq.Limit == nil || *gotReq.Limit != 20 {
			t.Fatalf("got mid=%q req=%+v", gotMid, gotReq)
		}
		var board proto.SwarmBoard
		if err := json.Unmarshal(rec.Body.Bytes(), &board); err != nil {
			t.Fatal(err)
		}
		if !board.Present || board.MachineID != "m-asst" || board.Members[1].MachineID != "m-asst" {
			t.Fatalf("unexpected board: %+v", board)
		}
	})

	t.Run("non-swarm assistant conversation returns 200 present=false", func(t *testing.T) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/no-swarm-conv/swarm", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var board proto.SwarmBoard
		if err := json.Unmarshal(rec.Body.Bytes(), &board); err != nil {
			t.Fatal(err)
		}
		if board.Present || len(board.Members) != 0 || len(board.Messages) != 0 {
			t.Fatalf("expected present=false empty board, got %+v", board)
		}
	})

	t.Run("restricted roles cannot read hidden space conversation", func(t *testing.T) {
		for _, role := range []string{"extension", "readonly", "scoped"} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/health-conv/swarm", nil)
			req.Header.Set(assistantwire.RoleHeader, role)
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("role=%s: status=%d, want 404; body=%s", role, rec.Code, rec.Body.String())
			}
		}
		// Full owner can still read health-conv.
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/health-conv/swarm", nil)
		req.Header.Set(assistantwire.RoleHeader, "full")
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("owner on health-conv: status=%d, want 200", rec.Code)
		}
	})

	t.Run("coding agent id rejected as 404 and deleted returns 410", func(t *testing.T) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/coding-agent-1/swarm", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("coding-agent-1: status=%d, want 404", rec.Code)
		}

		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/deleted-conv/swarm", nil))
		if rec.Code != http.StatusGone {
			t.Fatalf("deleted-conv: status=%d, want 410; body=%s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["code"] != "conversation_deleted" {
			t.Fatalf("deleted-conv body=%s", rec.Body.String())
		}
	})

	t.Run("bad id and bad query return 400", func(t *testing.T) {
		for _, path := range []string{
			"/api/v1/assistant/conversations/bad..id/swarm",
			"/api/v1/assistant/conversations/main-1/swarm?limit=-1",
			"/api/v1/assistant/conversations/main-1/swarm?summary=nope",
		} {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: status=%d, want 400", path, rec.Code)
			}
		}
	})
}

func TestAssistantSwarmErrorStatusMapping(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want int
		code string
	}{
		{"unsupported", &rpc.Error{Message: "unknown method session.swarm"}, http.StatusNotImplemented, swarmboard.CodeUnsupported},
		{"offline", apierr.ErrOffline, http.StatusServiceUnavailable, ""},
		{"not_found", &rpc.Error{Code: proto.CodeNotFound, Message: "missing"}, http.StatusNotFound, ""},
		{"deleted", db.ErrConversationDeleted, http.StatusGone, "conversation_deleted"},
		{"invalid_request", &rpc.Error{Code: "invalid_request", Message: "bad"}, http.StatusBadRequest, ""},
		{"plain unknown method", errors.New("unknown method"), http.StatusNotImplemented, swarmboard.CodeUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := newTestMux(stubHost{
				read: func(_ context.Context, _ string, _ proto.SwarmRequest) (proto.SwarmBoard, error) {
					return proto.SwarmBoard{}, tc.err
				},
			})
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/c1/swarm", nil))
			if rec.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", rec.Code, tc.want, rec.Body.String())
			}
			if tc.code != "" {
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["code"] != tc.code {
					t.Fatalf("code=%v want=%q body=%s", body["code"], tc.code, rec.Body.String())
				}
			}
		})
	}
}

func TestRewriteLogicalBoardStampsActiveMachineWithoutLeakingPrivateSegment(t *testing.T) {
	rawBoard := proto.SwarmBoard{
		Present:   true,
		Active:    true,
		SessionID: wireids.SessionID("agy2-private-seg"),
		LatestSeq: 4,
		Members: []proto.SwarmMember{
			{Name: "coordinator", Role: "coordinator", State: "waiting", SessionID: wireids.SessionID("agy2-private-seg")},
			{Name: "worker-1", Role: "worker", State: "working", SessionID: wireids.SessionID("agy2-worker-1")},
			{Name: "worker-2", Role: "worker", State: "stopped"},
		},
		Messages: []proto.SwarmMessage{{Seq: 4, Agent: "worker-1", Text: "working"}},
	}
	in, err := json.Marshal(rawBoard)
	if err != nil {
		t.Fatal(err)
	}
	out := swarmboard.RewriteLogicalBoard(in, "m-root", "conv-public", "m-active", "agy2-private-seg")
	var got proto.SwarmBoard
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.MachineID != "m-active" || got.SessionID != "conv-public" {
		t.Fatalf("board identity = (%q, %q), want (m-active, conv-public)", got.MachineID, got.SessionID)
	}
	if got.Members[0].MachineID != "m-root" || got.Members[0].SessionID != "conv-public" {
		t.Fatalf("coordinator leaked private segment: %+v", got.Members[0])
	}
	if got.Members[1].MachineID != "m-active" || got.Members[1].SessionID != "agy2-worker-1" {
		t.Fatalf("worker-1 should point at active machine: %+v", got.Members[1])
	}
	if got.Members[2].MachineID != "" || got.Members[2].SessionID != "" {
		t.Fatalf("worker-2 without session_id should stay empty: %+v", got.Members[2])
	}
}

func TestResolveMachineStrictVsDefault(t *testing.T) {
	// Coding agent row must be rejected in ResolveStrict (no fallback to defaultM).
	m, ok, err := swarmboard.ResolveMachine(
		"agy2-coding-1",
		swarmboard.ResolveStrict,
		"main-id", "m-main", "sup-id", "m-sup", "m-default",
		func(bool) ([]proto.Session, bool) { return nil, true },
		func(r []proto.Session) []proto.Session { return r },
		func() (string, bool, bool) { return "", false, false },
		func() string { return "" },
		func() string { return "" },
		func() string { return "" },
		func(string) bool { return true },
	)
	if err != nil || ok || m != "" {
		t.Fatalf("strict coding agent = (%q, %v, %v), want (\"\", false, nil)", m, ok, err)
	}

	// Deleted logical row returns ErrConversationDeleted in strict mode.
	_, _, err = swarmboard.ResolveMachine(
		"logical-del",
		swarmboard.ResolveStrict,
		"", "", "", "", "m-default",
		func(bool) ([]proto.Session, bool) { return nil, false },
		func(r []proto.Session) []proto.Session { return r },
		func() (string, bool, bool) { return "m-2", true, true },
		func() string { return "" },
		func() string { return "" },
		func() string { return "" },
		func(string) bool { return true },
	)
	if !errors.Is(err, db.ErrConversationDeleted) {
		t.Fatalf("deleted logical err = %v, want ErrConversationDeleted", err)
	}

	// ResolveDefault preserves fallback to defaultM for legacy callers.
	m, _, err = swarmboard.ResolveMachine(
		"unknown-id",
		swarmboard.ResolveDefault,
		"", "", "", "", "m-default",
		func(bool) ([]proto.Session, bool) { return nil, false },
		func(r []proto.Session) []proto.Session { return r },
		nil,
		func() string { return "" },
		func() string { return "" },
		func() string { return "" },
		func(string) bool { return true },
	)
	if err != nil || m != "m-default" {
		t.Fatalf("default fallback = (%q, %v), want (m-default, nil)", m, err)
	}
}
