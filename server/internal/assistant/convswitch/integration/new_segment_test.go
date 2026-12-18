package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNewSegment(t *testing.T) {
	const request = `{"operation_id":"rotate","expected_epoch":1,"machine_id":"server","carry":"summary"}`
	for _, tc := range []struct {
		name, id, body, role string
		change               func(*proto.Session)
	}{
		{"summary", "lead-multi", request, "", nil},
		{"reference", "lead-multi", strings.Replace(request, "summary", "reference", 1), "", nil},
		{"none", "lead-multi", strings.Replace(request, "summary", "none", 1), "", nil},
		{"working", "lead-multi", request, "", func(s *proto.Session) { s.Status = proto.StatusWorking }},
		{"compacting", "lead-multi", request, "", func(s *proto.Session) { s.Compaction = &proto.Compaction{State: proto.CompactionRunning} }},
		{"archived", "lead-multi", request, "", func(s *proto.Session) { s.Archived = true }},
		{"agent", "lead-multi", request, "", func(s *proto.Session) { s.Assistant = false }},
		{"main", "main-chat", request, "", nil},
		{"limited", "lead-multi", request, "answer", nil},
		{"invalid", "lead-multi", strings.Replace(request, "summary", "other", 1), "", nil},
		{"missing", "lead-multi", strings.Replace(request, `,"carry":"summary"`, "", 1), "", nil},
		{"retarget", "lead-multi", strings.Replace(request, `}`, `,"launcher":"claude"}`, 1), "", nil},
		{"stale", "lead-multi", strings.Replace(request, `epoch":1`, `epoch":2`, 1), "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, store := newHandoffFixture(t, false, assistantwire.ModelBinding{})
			row := proto.Session{MachineID: "server", SessionID: tc.id, Assistant: true, Agent: "codex", Launcher: "codex", Status: proto.StatusIdle, Model: "example-model", Effort: "high"}
			if tc.change != nil {
				tc.change(&row)
			}
			hub.sessions[[2]string{"server", tc.id}] = row
			post := func(body string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/"+tc.id+"/new-segment", strings.NewReader(body))
				r.Header.Set(assistantwire.RoleHeader, tc.role)
				w := httptest.NewRecorder()
				s.ServeHTTP(w, r)
				return w
			}
			w := post(tc.body)
			ops := store.startedSwitches()
			if tc.name != "reference" && tc.name != "summary" && tc.name != "none" {
				if w.Code < 400 || len(ops) != 0 {
					t.Fatalf("unexpected rotation: %d %s %+v", w.Code, w.Body, ops)
				}
				if (tc.name == "working" || tc.name == "compacting") && !strings.Contains(w.Body.String(), assistantwire.CodeConversationBusy) {
					t.Fatalf("expected busy: %s", w.Body)
				}
				return
			}
			if w.Code != http.StatusOK || len(ops) != 1 {
				t.Fatalf("start: %d %s %+v", w.Code, w.Body, ops)
			}
			req := decodeSwitchReq(t, ops[0])
			if !req.FreshSegment || string(req.Carry) != tc.name || req.Launcher != row.Launcher || req.Model != row.Model || req.Effort != row.Effort || req.MachineID != row.MachineID {
				t.Fatalf("lost current execution: %+v", req)
			}
			if retry := post(tc.body); retry.Code != http.StatusOK || len(store.startedSwitches()) != 1 {
				t.Fatalf("replay: %d %s", retry.Code, retry.Body)
			}
			if tc.name == "none" && post(request).Code < 400 {
				t.Fatal("operation reused with a different carry mode")
			}
		})
	}
}

// A lost response can be retried after preparation supplied a default permission mode.
func TestNewSegmentReplayAfterActivation(t *testing.T) {
	ctx := t.Context()
	store, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	hub := newHandoffTestHub()
	hub.sessions[[2]string{"server", "chat"}] = proto.Session{MachineID: "server", SessionID: "chat", Assistant: true, Agent: "codex", Launcher: "codex", Status: proto.StatusIdle}
	svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}})
	const body = `{"operation_id":"rotate","expected_epoch":1,"machine_id":"server","carry":"summary"}`
	post := func(request string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/assistant/conversations/chat/new-segment", strings.NewReader(request)))
		return w
	}
	check := func(phase string) {
		t.Helper()
		w := post(body)
		var receipt map[string]any
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt["phase"] != phase || receipt["operation_id"] != "rotate" {
			t.Fatalf("want %s receipt, got %d %s", phase, w.Code, w.Body)
		}
	}
	check("preparing")
	op, err := store.ConversationSwitch(ctx, "server", "chat", "rotate")
	if err != nil || op == nil {
		t.Fatalf("initial operation: %+v, %v", op, err)
	}
	req := decodeSwitchReq(t, *op)
	if req.PermissionMode != "" {
		t.Fatalf("expected an omitted source permission mode, got %q", req.PermissionMode)
	}
	next := logwire.Segment{ID: "second", MachineID: "server", SessionID: "target", Engine: "codex", Launcher: req.Launcher, PermissionMode: "default"}
	if err := store.PrepareConversationSegment(ctx, "server", "chat", "rotate", next, db.SegmentRoute{Runtime: req.Runtime, Channel: req.Channel}, 1); err != nil {
		t.Fatal(err)
	}
	if err := store.ActivateConversationSegment(ctx, "server", "chat", "rotate", 1); err != nil {
		t.Fatal(err)
	}
	check("active")
	checkBoundary := func() {
		t.Helper()
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/assistant/conversations/chat/segments?machine_id=server", nil))
		var state struct {
			Reference bool                      `json:"reference_carry"`
			Sections  []db.FreshSessionBoundary `json:"fresh_sessions"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &state) != nil || !state.Reference ||
			len(state.Sections) != 1 || state.Sections[0].Ordinal != 2 || state.Sections[0].AfterSeq != 1 ||
			state.Sections[0].Kind != "summary" || state.Sections[0].StartedAt.IsZero() {
			t.Fatalf("missing manual boundary: %d %s", w.Code, w.Body)
		}
	}
	checkBoundary()
	if ok, err := store.AcceptIdleConversationSwitch(ctx, "server", "chat", "rotate", 1); err != nil || !ok {
		t.Fatalf("accept: %v, %v", ok, err)
	}
	check("accepted")
	checkBoundary()
	for _, changed := range []string{strings.Replace(body, "summary", "none", 1), strings.Replace(body, `epoch":1`, `epoch":2`, 1)} {
		if w := post(changed); w.Code < 400 {
			t.Fatalf("accepted changed intent: %s", changed)
		}
	}
	c, err := store.LogicalConversation(ctx, "server", "chat")
	if err != nil || c == nil || c.Epoch != 2 || len(c.Segments) != 2 || c.Switch != nil {
		t.Fatalf("replayed rotation changed the conversation: %+v, %v", c, err)
	}
}
