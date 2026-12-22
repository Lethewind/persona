package logicalhistory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type contextReadHost struct {
	conversationReadHost
	nodes *contextNodes
}

func (h contextReadHost) PhysicalDevices() ports.Devices { return h.nodes }

type contextNodes struct {
	ports.Devices
	got []string
}

func (n *contextNodes) CallNode(_ context.Context, mid, method string, params json.RawMessage) (json.RawMessage, error) {
	n.got = []string{mid, method, string(params)}
	return json.RawMessage(`{"rules":[]}`), nil
}

func TestContextDetailRoute(t *testing.T) {
	base := platformtest.NewBase(t)
	nodes := &contextNodes{}
	c := New(contextReadHost{conversationReadHost{fakeHost{base}}, nodes}, nil)
	c.Routes()
	store := &struct {
		*platformtest.MemStore
		ports.LogicalConversationStore
	}{base.MemStore(), inputStore{}}
	base.SetStore(store)
	mux := http.NewServeMux()
	mux.HandleFunc(assistantwire.RouteSessionContextDetail, base.Route(assistantwire.RouteSessionContextDetail))
	read := func(role string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/origin/logical/context-detail?cwd=ignored", nil)
		req.Header.Set(assistantwire.RoleHeader, role)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Header())
		}
		return w.Code
	}
	for _, role := range []string{"", "extension", "read_only", "answer"} {
		if read(role) != 403 || nodes.got != nil {
			t.Fatal(role, nodes.got)
		}
	}
	if read("full") != 200 || nodes.got[0] != "origin" || nodes.got[2] != `{"session_id":"logical"}` {
		t.Fatal(nodes.got)
	}
	conv := &db.LogicalConversation{MachineID: "origin", SessionID: "logical", Segments: []logwire.Segment{
		{State: "retired", MachineID: "origin", SessionID: "logical", Ordinal: 1},
		{State: "active", MachineID: "other", SessionID: "physical", Ordinal: 2},
	}}
	store.LogicalConversationStore = inputStore{conv: conv}
	if read("full") != 200 || nodes.got[0] != "other" || nodes.got[1] != proto.MethodSessionContextDetail || nodes.got[2] != `{"session_id":"physical"}` {
		t.Fatal(nodes.got)
	}
	conv.SessionID = "another"
	nodes.got = nil
	if read("full") != 404 || nodes.got != nil {
		t.Fatal("private segment accepted")
	}
}
