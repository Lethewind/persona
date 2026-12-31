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
	c := New(contextReadHost{conversationReadHost{fakeHost{base}}, nodes})
	c.Routes()
	store := &struct {
		*platformtest.MemStore
		ports.LogicalConversationStore
	}{base.MemStore(), inputStore{}}
	base.SetStore(store)
	mux := http.NewServeMux()
	mux.HandleFunc(assistantwire.RouteSessionContextDetail, base.Route(assistantwire.RouteSessionContextDetail))
	read := func(role string) (int, []byte) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/origin/logical/context-detail?cwd=ignored", nil)
		req.Header.Set(assistantwire.RoleHeader, role)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Header())
		}
		return w.Code, w.Body.Bytes()
	}
	for _, role := range []string{"", "extension", "read_only", "answer"} {
		if code, _ := read(role); code != 403 || nodes.got != nil {
			t.Fatal(role, nodes.got)
		}
	}
	code, body := read("full")
	if code != 200 || nodes.got[0] != "origin" || nodes.got[2] != `{"session_id":"logical"}` {
		t.Fatal(code, nodes.got)
	}
	var nonLogical map[string]any
	if err := json.Unmarshal(body, &nonLogical); err != nil || nonLogical["active_segment_id"] != nil {
		t.Fatalf("unexpected active_segment_id on non-logical session: %s (%v)", body, err)
	}
	conv := &db.LogicalConversation{MachineID: "origin", SessionID: "logical", Segments: []logwire.Segment{
		{ID: "seg-1", State: "retired", MachineID: "origin", SessionID: "logical", Ordinal: 1},
		{ID: "seg-2", State: "active", MachineID: "other", SessionID: "physical", Ordinal: 2},
	}}
	store.LogicalConversationStore = inputStore{conv: conv}
	code, body = read("full")
	if code != 200 || nodes.got[0] != "other" || nodes.got[1] != proto.MethodSessionContextDetail || nodes.got[2] != `{"session_id":"physical"}` {
		t.Fatal(code, nodes.got)
	}
	var logical map[string]any
	if err := json.Unmarshal(body, &logical); err != nil || logical["active_segment_id"] != "seg-2" || logical["active_segment_ordinal"] != float64(2) {
		t.Fatalf("expected active segment metadata in logical context detail, got: %s (%v)", body, err)
	}
	conv.SessionID = "another"
	nodes.got = nil
	if code, _ := read("full"); code != 404 || nodes.got != nil {
		t.Fatal("private segment accepted")
	}
}
