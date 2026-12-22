package convpins

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPlacementRulesAndViews(t *testing.T) {
	ctx := t.Context()
	store := new(grouptest.Store)
	if err := store.PutSetting(ctx, ArchiveKey, map[string]*struct{}{"archived-lark": {}}); err != nil {
		t.Fatal(err)
	}
	edit, _, err := settings.ReadForEdit(ctx, store, &struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	same := func(a, b string) bool { return a == b }
	valid := func(id string) bool { return id != "" && !strings.Contains(id, "/") }

	origins := map[string][2]string{
		"lark-agent-1": {"lark_agent", "ext-lark"},
		"larkx-1":      {"channel", "larkx"},
		"feishu-1":     {"channel", channel.Feishu},
		"user-1":       {"user", ""},
		"wechat-1":     {"channel", "wechat"},
	}
	resolve := func(id string) (string, string, string, error) {
		o, ok := origins[id]
		if !ok {
			return "", "", "", ErrMissing
		}
		return "server", o[0], o[1], nil
	}

	var placements []assistantwire.ConversationPlacement
	pins := []assistantwire.ConversationPin{{ConversationID: "lark-agent-1", MachineID: "server"}}
	leaders := []string{"lead-1"}

	// Non-Lark conversations are rejected with ErrPlacementOrigin.
	for _, id := range []string{"user-1", "wechat-1"} {
		if _, _, err := ApplyPlacement(ctx, edit, &placements, &pins, leaders, "main-1", "bg-1", id, true, false, same, resolve); err != ErrPlacementOrigin {
			t.Fatalf("%s: got err=%v, want ErrPlacementOrigin", id, err)
		}
	}

	// Main, background supervisor, and direction leaders are rejected with ErrPlacementRole.
	for _, id := range []string{"main-1", "bg-1", "lead-1"} {
		if _, _, err := ApplyPlacement(ctx, edit, &placements, &pins, leaders, "main-1", "bg-1", id, true, false, same, resolve); err != ErrPlacementRole {
			t.Fatalf("%s: got err=%v, want ErrPlacementRole", id, err)
		}
	}

	// Archived conversation is rejected with ErrArchived.
	if _, _, err := ApplyPlacement(ctx, edit, &placements, &pins, leaders, "main-1", "bg-1", "archived-lark", true, false, same, resolve); err != ErrArchived {
		t.Fatalf("archived-lark: got err=%v, want ErrArchived", err)
	}

	// All three Lark origins succeed and clear any ordinary pin.
	for _, id := range []string{"lark-agent-1", "larkx-1", "feishu-1"} {
		rec, touched, err := ApplyPlacement(ctx, edit, &placements, &pins, leaders, "main-1", "bg-1", id, true, false, same, resolve)
		if err != nil || !rec.ListedInAgents || !rec.Changed || touched != "server" {
			t.Fatalf("move %s to agents: rec=%+v touched=%q err=%v", id, rec, touched, err)
		}
	}
	if len(pins) != 0 {
		t.Fatalf("expected ordinary pin on lark-agent-1 to be dropped, got %+v", pins)
	}

	// Repeat move is idempotent.
	if rec, _, err := ApplyPlacement(ctx, edit, &placements, &pins, leaders, "main-1", "bg-1", "lark-agent-1", true, false, same, resolve); err != nil || rec.Changed {
		t.Fatalf("repeat move: rec=%+v err=%v", rec, err)
	}

	// ApplyPlacementViews projects ListedInAgents onto SessionView entries.
	views := map[string]*assistantwire.SessionView{
		"lark-agent-1": {MachineID: "server", SessionID: "lark-agent-1", Origin: "lark_agent"},
		"user-1":       {MachineID: "server", SessionID: "user-1", Origin: "user"},
	}
	view := func(id, machine string) *assistantwire.SessionView {
		v := views[id]
		if v == nil {
			v = &assistantwire.SessionView{MachineID: machine, SessionID: id}
			views[id] = v
		}
		return v
	}
	ApplyPlacementViews(views, view, placements, "main-1", "bg-1", leaders, valid)
	for _, id := range []string{"lark-agent-1", "larkx-1", "feishu-1"} {
		if views[id] == nil || !views[id].ListedInAgents {
			t.Fatalf("views[%s].ListedInAgents = false, want true", id)
		}
	}
	if views["user-1"].ListedInAgents {
		t.Fatalf("user-1 unexpectedly marked ListedInAgents")
	}

	// Moving back to chats succeeds and is idempotent.
	if rec, touched, err := ApplyPlacement(ctx, edit, &placements, &pins, leaders, "main-1", "bg-1", "lark-agent-1", false, false, same, resolve); err != nil || rec.ListedInAgents || !rec.Changed || touched != "server" {
		t.Fatalf("move back: rec=%+v touched=%q err=%v", rec, touched, err)
	}
	if rec, _, err := ApplyPlacement(ctx, edit, &placements, &pins, leaders, "main-1", "bg-1", "lark-agent-1", false, false, same, resolve); err != nil || rec.Changed {
		t.Fatalf("repeat move back: rec=%+v err=%v", rec, err)
	}
}

func TestRegisterPlacementRouteAuthAndValidation(t *testing.T) {
	mux := http.NewServeMux()
	var calls []struct {
		id     string
		listed bool
	}
	RegisterPlacement(func(pattern string, handler http.HandlerFunc) { mux.Handle(pattern, handler) }, "assistant", func(id string) bool { return id != "" && !strings.Contains(id, " ") }, func(_ context.Context, id string, listed bool) (assistantwire.ConversationPlacementReceipt, error) {
		calls = append(calls, struct {
			id     string
			listed bool
		}{id, listed})
		if id == "bad-origin" {
			return assistantwire.ConversationPlacementReceipt{}, ErrPlacementOrigin
		}
		return assistantwire.ConversationPlacementReceipt{ConversationID: "lark-1", ListedInAgents: listed, Changed: true}, nil
	})

	do := func(path, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	if rec := do("/api/v1/assistant/conversations/lark-1/placement", `{"placement":"agents"}`, map[string]string{assistantwire.RoleHeader: "readonly"}); rec.Code != http.StatusForbidden {
		t.Fatalf("readonly status = %d, want 403", rec.Code)
	}
	if rec := do("/api/v1/assistant/conversations/lark-1/placement", `{"placement":"agents"}`, map[string]string{assistantwire.ExtensionHeader: "ext-a"}); rec.Code != http.StatusForbidden {
		t.Fatalf("extension status = %d, want 403", rec.Code)
	}
	if rec := do("/api/v1/assistant/conversations/lark-1/placement", `{"placement":"other"}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid placement status = %d, want 400", rec.Code)
	}
	if rec := do("/api/v1/assistant/conversations/bad-origin/placement", `{"placement":"agents"}`, nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "conversation_origin_ineligible") {
		t.Fatalf("ineligible origin: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := do("/api/v1/assistant/conversations/lark-1/placement", `{"placement":"agents"}`, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"listed_in_agents":true`) {
		t.Fatalf("move to agents: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := do("/api/v1/assistant/conversations/lark-1/placement", `{"placement":"chats"}`, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"listed_in_agents":false`) {
		t.Fatalf("move to chats: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(calls) != 3 {
		t.Fatalf("calls = %+v, want 3", calls)
	}
}

func TestResolveConversationIneligibleError(t *testing.T) {
	same := func(a, b string) bool { return a == b }
	readLogical := func() ([]db.LogicalConversation, error) { return nil, nil }
	lookup := func(machine string) (proto.Session, bool) {
		return proto.Session{MachineID: machine, SessionID: "guest-1", Assistant: true}, true
	}
	inspectGuest := func(string, proto.Session) (string, string, string, bool, bool, bool) {
		return "lark_agent", "larkx", "", true, false, true
	}
	if _, _, _, err := ResolveConversation("guest-1", "server", "server", "assistant", true, false, ErrPlacementRole, ErrPlacementRole, []string{"server"}, readLogical, same, lookup, func(m string) string { return m }, inspectGuest); err != ErrPlacementRole {
		t.Fatalf("placement guest error = %v, want ErrPlacementRole", err)
	}
	if _, _, _, err := ResolveConversation("guest-1", "server", "server", "assistant", true, false, ErrRole, ErrMissing, []string{"server"}, readLogical, same, lookup, func(m string) string { return m }, inspectGuest); err != ErrMissing {
		t.Fatalf("pin guest error = %v, want ErrMissing", err)
	}
}
