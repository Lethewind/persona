package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// One computer may keep conversations under a former id and under its current one: either id opens both.
func TestLogicalAliasOpensTheSameRoot(t *testing.T) {
	ctx := t.Context()
	d, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(d.AdoptConversation(ctx, "former-server", "old-chat", "old-one", "claude", "h-old-chat"))
	must(d.BeginConversationSwitch(ctx, "former-server", "old-chat", db.ConversationSwitch{OperationID: "op", ExpectedEpoch: 1,
		SourceSegment: "old-one", Request: json.RawMessage(`{}`)}))
	must(d.PrepareConversationSegment(ctx, "former-server", "old-chat", "op",
		makeSegment("old-two", 0, "server", "old-active", "claude", "h-old-active", 0, nil, ""), db.SegmentRoute{}, 0))
	must(d.ActivateConversationSegment(ctx, "former-server", "old-chat", "op", 1))
	must(d.ResolveConversationSwitch(ctx, "former-server", "old-chat", "op", "accepted", ""))
	must(d.AdoptConversation(ctx, "server", "new-chat", "new-one", "claude", "h-new-chat"))
	must(d.AdoptConversation(ctx, "former-server", "split-chat", "split-one", "claude", "h1"))
	must(d.AdoptConversation(ctx, "server", "split-chat", "split-two", "claude", "h2"))
	h := newHistoryTestHarnessOn(t, d, func(_, _ string, raw json.RawMessage) (json.RawMessage, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		return json.RawMessage(`{"items":[],"history":"h-` + p.SessionID + `","from_seq":0,"to_seq":0}`), nil
	})
	var rows []proto.Session
	for _, id := range []string{"old-chat", "old-active", "new-chat", "split-chat"} {
		rows = append(rows, proto.Session{SessionID: id, Cwd: "/home/u/.persona/assistant", Agent: "claude", Assistant: true, Rev: 1})
	}
	h.devs.setSessions("server", rows)
	items := func(machine, session string) error {
		return h.peer.Call(ctx, devicewire.MethodCall, devicewire.NodeCall{MachineID: machine,
			Method: assistant.DeviceSessionItems, Params: json.RawMessage(`{"session_id":"` + session + `"}`)}, nil)
	}
	segments := func(machine, session string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/"+session+"/segments?machine_id="+machine, nil))
		return rec
	}
	for _, session := range []string{"old-chat", "new-chat"} {
		for _, machine := range []string{"former-server", "server"} {
			if err := items(machine, session); err != nil {
				t.Errorf("items of %s through %s: %v", session, machine, err)
			}
			if rec := segments(machine, session); rec.Code != http.StatusOK {
				t.Errorf("segments of %s through %s: %d %s", session, machine, rec.Code, rec.Body)
			}
		}
	}
	// A private segment stays private, and another computer is no alias.
	if err := items("server", "old-active"); err == nil {
		t.Error("a private segment opened")
	}
	if rec := segments("elsewhere", "old-chat"); rec.Code == http.StatusOK {
		t.Errorf("an unrelated computer opened the root: %s", rec.Body)
	}
	// The two ids naming different conversations stay refused, whichever is asked.
	for _, machine := range []string{"former-server", "server"} {
		if err := items(machine, "split-chat"); err == nil || !strings.Contains(err.Error(), db.ErrConversationEpoch.Error()) {
			t.Errorf("conflicting roots through %s: %v", machine, err)
		}
		if rec := segments(machine, "split-chat"); rec.Code == http.StatusOK {
			t.Errorf("conflicting roots' segments through %s: %s", machine, rec.Body)
		}
	}
}
