//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// A guest conversation (#5195) starts in its own directory, with only its instructions there (none of the assistant's
// connectors, CLIs or skills prepared), and the node is asked to start it as a guest with its tools; it hands out no
// tasks. The hub remembers it.
func TestGuestConversationStart(t *testing.T) {
	f, s, _ := guestService(t)
	w := postConversation(t, s, `{"prompt":"张三问：部署脚本在哪","purpose":"lark.agent","report_tasks":true,"guest":{"tools":["lark_agent_reply"]}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var out struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if len(f.prepared) != 0 || len(f.guestPrepared) != 1 {
		t.Fatalf("prepared %v, guest prepared %v", f.prepared, f.guestPrepared)
	}
	if p := f.guestPrepared[0]; p["dir"] != guestDir || !strings.Contains(p["claude_md"].(string), "访客对话") {
		t.Fatalf("guest prepare: %v", p)
	}
	send := f.sends[len(f.sends)-1]
	guest, _ := send["guest"].(map[string]any)
	if send["cwd"] != "/home/me/.persona/guest" || guest == nil || !slices.Equal(anyStrings(guest["tools"]), []string{"lark_agent_reply"}) {
		t.Fatalf("assistant.send: %v", send)
	}
	tools, ok, err := s.guestOf(context.Background(), "server", out.Session.SessionID)
	if err != nil || !ok || !slices.Equal(tools, []string{"lark_agent_reply"}) {
		t.Fatalf("guestOf = %v %v %v", tools, ok, err)
	}
	if _, reporter := s.reporterOf(context.Background(), out.Session.SessionID); reporter {
		t.Fatal("a guest conversation was made a task reporter")
	}
	// An ordinary one is as before.
	if w := postConversation(t, s, `{"prompt":"hi"}`); w.Code != http.StatusOK || len(f.prepared) != 1 {
		t.Fatalf("an ordinary conversation: %d, prepared %d", w.Code, len(f.prepared))
	}
	if _, guest := f.sends[len(f.sends)-1]["guest"]; guest {
		t.Fatal("an ordinary conversation was started as a guest")
	}
}

// A guest's first tool discovery can happen before assistant.send answers. Its registered id and declared tools must already exist at that point, not after the node has started a model with an empty list.
func TestGuestConversationRegistersBeforeDiscovery(t *testing.T) {
	f, s, _ := guestService(t)
	devices := newFleetDevs()
	devices.add("server", "server")
	s.devs = devices
	setHub(s, &startingPrivacyHub{Hub: f, onStart: func(p DeviceCall) error {
		var send struct {
			NewSessionID string `json:"new_session_id"`
		}
		if err := json.Unmarshal(p.Params, &send); err != nil {
			t.Fatal(err)
		}
		if send.NewSessionID == "" {
			t.Fatal("guest start has no registered session id")
		}
		names := func() []string {
			out := privacyRequest(t, s, "server", "mcp.tools", map[string]any{"assistant": true, "session_id": send.NewSessionID, "guest": true})
			var names []string
			for _, tool := range out.(map[string]any)["tools"].([]proto.Tool) {
				names = append(names, tool.Name)
			}
			return names
		}()
		if !slices.Equal(names, []string{"lark_agent_reply"}) {
			t.Fatalf("tools during guest start: %v", names)
		}
		return nil
	}})
	w := postConversation(t, s, `{"prompt":"search","guest":{"tools":["lark_agent_reply"]}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var out struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	send := f.sends[len(f.sends)-1]
	if out.Session.SessionID == "" || send["new_session_id"] != out.Session.SessionID {
		t.Fatalf("registered and started ids differ: %q %q", send["new_session_id"], out.Session.SessionID)
	}
}

// A failed start must not leave a registered guest with no process behind it.
func TestGuestConversationFailedStartForgetsRegistration(t *testing.T) {
	f, s, _ := guestService(t)
	f.failAssistant = errors.New("cannot start")
	guestID := ""
	f.onAssistantSend = func(_ *fakeHub, send map[string]any) {
		guestID, _ = send["new_session_id"].(string)
	}
	w := postConversation(t, s, `{"prompt":"search","guest":{"tools":["lark_agent_reply"]}}`)
	if w.Code == http.StatusOK {
		t.Fatalf("start unexpectedly succeeded: %s", w.Body)
	}
	if guestID == "" {
		t.Fatal("the failed guest was not started under its registered id")
	}
	if _, guest, err := s.guestOf(context.Background(), "server", guestID); err != nil || guest {
		t.Fatalf("failed guest is still registered: guest=%v err=%v", guest, err)
	}
}

// A guest keeps the purpose's launcher and model, on Claude Code's CLI: a record an older hub stored with the Agent SDK runtime starts it with no runtime. Its no-built-in-tools restriction is the node's.
func TestGuestConversationKeepsThePurposesModel(t *testing.T) {
	f, s, _ := guestService(t)
	if err := s.store().PutSetting(context.Background(), models.ModelRecordKey("lark.agent"),
		json.RawMessage(`{"revision":1,"binding":{"provider":"launcher.claude","model":"test-guest","runtime":"agentsdk"}}`)); err != nil {
		t.Fatal(err)
	}
	w := postConversation(t, s, `{"prompt":"search","purpose":"lark.agent","guest":{"tools":["lark_chats"]}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	send := f.sends[len(f.sends)-1]
	if _, ok := send["runtime"]; ok {
		t.Fatalf("guest runtime: %v", send["runtime"])
	}
	if send["launcher"] != "claude" || send["model"] != "test-guest" || send["model_fingerprint"] == nil {
		t.Fatalf("guest lost its model binding: %v", send)
	}
}

// guest.tools are a connector's tools only, one to eight of them; a guest is not the main conversation or in a space; a node without guest conversations starts none.
func TestGuestConversationRefusals(t *testing.T) {
	f, s, _ := guestService(t)
	for _, body := range []string{
		`{"prompt":"x","guest":{"tools":[]}}`,
		`{"prompt":"x","guest":{"tools":["agent_start"]}}`,  // the assistant's own
		`{"prompt":"x","guest":{"tools":["computer_run"]}}`, // Cua's
		`{"prompt":"x","guest":{"tools":["phone_contacts"]}}`,
		`{"prompt":"x","guest":{"tools":["lark_agent_reply","lark_agent_reply"]}}`,
		`{"prompt":"x","main":true,"guest":{"tools":["lark_agent_reply"]}}`,
	} {
		if w := postConversation(t, s, body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	// In the health space: an extension may start nothing there (#12097), and for anyone else a guest is not in a space.
	inSpace := `{"prompt":"x","space":"health","guest":{"tools":["lark_agent_reply"]}}`
	if w := postConversation(t, s, inSpace); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "permission_denied") {
		t.Errorf("an extension's guest in the health space: %d %s", w.Code, w.Body)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations", strings.NewReader(inSpace))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "neither the main one nor in a space") {
		t.Errorf("a guest in the health space: %d %s", w.Code, w.Body)
	}
	f.noGuest = true
	w = postConversation(t, s, `{"prompt":"x","guest":{"tools":["lark_agent_reply"]}}`)
	if w.Code == http.StatusOK || !strings.Contains(w.Body.String(), "这台电脑上的 Persona") {
		t.Fatalf("an old node: %d %s", w.Code, w.Body)
	}
	if len(f.sends) != 0 || len(f.prepared) != 0 {
		t.Fatalf("something started: sends %v, prepared %v", f.sends, f.prepared)
	}
}

// A guest conversation is listed and may call only its own tools; an ordinary conversation keeps every tool, and a conversation the node says is a guest the hub does not know gets none.
func TestGuestConversationTools(t *testing.T) {
	ft := newFleetTest(t) // the nodes' requests are the fleet's
	ft.f.hello.Assistant.MachineID = "mac"
	s := ft.s
	setSettings(t, s, func(v *Settings) { v.ToolFolding = ptr(false) }) // legacy catalog/guest fixture (#23568)
	ext := &guestExt{}
	s.SetExtensions(ext)
	ctx := context.Background()
	if err := s.guestSet(ctx, "mac", "g1", []string{"lark_agent_reply"}); err != nil {
		t.Fatal(err)
	}
	names := func(session string, guest bool) []string {
		var got []string
		out := privacyRequest(t, s, "mac", "mcp.tools", map[string]any{"assistant": true, "session_id": session, "guest": guest})
		for _, tool := range out.(map[string]any)["tools"].([]proto.Tool) {
			got = append(got, tool.Name)
		}
		return got
	}
	call := func(session, name string, guest bool) proto.ToolResult {
		return privacyRequest(t, s, "mac", "mcp.call", map[string]any{"assistant": true, "session_id": session, "name": name, "args": map[string]any{}, "guest": guest}).(proto.ToolResult)
	}
	if got := names("g1", true); !slices.Equal(got, []string{"lark_agent_reply"}) {
		t.Fatalf("the guest's tools: %v", got)
	}
	if got := names("o1", false); !slices.Contains(got, "agent_start") || !slices.Contains(got, "lark_chats") || !slices.Contains(got, "computer_run") {
		t.Fatalf("an ordinary conversation's tools: %v", got)
	}
	if got := names("unknown", true); len(got) != 0 {
		t.Fatalf("an unknown guest's tools: %v", got)
	}
	// On another machine the same id is not that guest.
	raw, _ := json.Marshal(map[string]any{"assistant": true, "session_id": "g1"})
	if out, _, _ := s.NodeRequest(ctx, "laptop", "mcp.tools", raw); len(out.(map[string]any)["tools"].([]proto.Tool)) < 2 {
		t.Fatal("another machine's conversation was taken for the guest")
	}
	if res := call("g1", "lark_agent_reply", true); res.IsError {
		t.Fatalf("its own tool: %+v", res)
	}
	for _, name := range []string{"lark_chats", "computer_run", "agent_start", "kb_search", "phone_contacts"} {
		if res := call("g1", name, false); !res.IsError {
			t.Errorf("the guest called %s: %+v", name, res)
		}
	}
	if res := call("unknown", "lark_chats", true); !res.IsError {
		t.Error("an unknown guest called a tool")
	}
	if !slices.Equal(ext.called, []string{"lark_agent_reply"}) {
		t.Fatalf("the extensions ran %v", ext.called)
	}
	if res := call("o1", "lark_chats", false); res.IsError {
		t.Fatalf("an ordinary conversation's call: %+v", res)
	}
}

// A guest conversation gets no live snapshot, and a later message keeps what it started on.
func TestGuestConversationContextAndSends(t *testing.T) {
	_, s, _ := guestService(t)
	ctx := context.Background()
	if err := s.guestSet(ctx, "server", "g1", []string{"lark_agent_reply"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"session_id": "g1"})
	out, handled, err := s.NodeAnswer(ctx, "server", "assistant.context", raw)
	if err != nil || !handled {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(out); string(b) != "{}" {
		t.Fatalf("the guest's snapshot: %s", b)
	}
	params, err := s.SendParams(ctx, SendParams{MachineID: "server", SessionID: "g1", Params: map[string]any{
		"text": "more", "launcher": "codex", "model": "m", "runtime": "agent_sdk", "permission_mode": "bypassPermissions"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(params) != 5 || params["text"] != "more" || params["is_main"] != false || params["supervision_instructions"] != "" || params["origin_known"] != true ||
		params["model_source"] != (modelhttp.Source{Role: "main", Session: "g1"}) {
		t.Fatalf("a guest's send params: %v", params)
	}
}

// An extension asks what the hub's assistant can do before relying on guest conversations.
func TestAssistantCapabilities(t *testing.T) {
	_, s, _ := guestService(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/capabilities", nil)
	r.Header.Set(RoleHeader, roleExtension)
	s.ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"guest_conversations":true`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
func anyStrings(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	if out == nil {
		if ss, ok := v.([]string); ok {
			return ss
		}
	}
	return out
}
func TestGoldenGuestClaudeMD(t *testing.T) {
	f, s, _ := guestService(t)
	f.hello.Owner = "示例用户"
	if _, err := s.guestPrepare(context.Background(), "server", false); err != nil {
		t.Fatal(err)
	}
	golden(t, "guest_claude_md", f.guestPrepared[0]["claude_md"].(string))
}

// While the record of guests cannot be read, a conversation's tools are refused (the guest's could be any), but the user's own conversations keep their snapshot and their picks: the node keeps those from a guest by itself.
func TestGuestRecordUnreadable(t *testing.T) {
	ft := newFleetTest(t)
	s := ft.s
	s.SetExtensions(&guestExt{})
	// Isolate the guest-record failure: an unreadable deletion ledger separately refuses conversation access, including an otherwise ordinary conversation.
	ft.st.FailKey(guestsKey, errors.New("database down"))
	ctx := context.Background()
	raw, _ := json.Marshal(map[string]any{"assistant": true, "session_id": "o1", "name": "lark_chats", "args": map[string]any{}})
	out, _, err := s.NodeRequest(ctx, "mac", "mcp.call", raw)
	if err != nil || !out.(proto.ToolResult).IsError {
		t.Fatalf("a call while guests are unreadable: %+v %v", out, err)
	}
	if s.isGuest(ctx, "mac", "o1") {
		t.Fatal("an ordinary conversation counted as a guest")
	}
	params, err := s.SendParams(ctx, SendParams{MachineID: "mac", SessionID: "o1", Params: map[string]any{"text": "hi", "launcher": "claude"}})
	if err != nil || params["launcher"] != "claude" {
		t.Fatalf("an ordinary conversation's pick: %v %v", params, err)
	}
}

// GuestIsolation runtime (#20011): when assistant.send returns a runtime session_id with guest_runtime=true
// (regardless of runtime prefix), startConversationOn adopts it, mirrors guest ownership onto it, keeps the
// placeholder mapping so node MCP callbacks resolve to the active runtime session, and refuses a mismatched
// session_id when guest_runtime is false.
func TestGuestConversationAdoptsGuestRuntimeSessionID(t *testing.T) {
	for _, runtimeSID := range []string{"agy-guest-42", "customrt-guest-99"} {
		t.Run("guest_runtime=true adopts "+runtimeSID, func(t *testing.T) {
			ft := newFleetTest(t)
			ft.f.hello.Assistant.MachineID = "mac"
			ft.f.settings = &Settings{MachineID: "mac"}
			ft.f.sessions["mac"] = nil
			s := ft.s
			setSettings(t, s, func(v *Settings) { v.ToolFolding = ptr(false) })
			ext := &guestExt{}
			s.SetExtensions(ext)
			ctx := context.Background()
			placeholderID := ""
			ft.f.assistantAnswer = func(a map[string]any) map[string]any {
				placeholderID, _ = a["new_session_id"].(string)
				return map[string]any{"session_id": runtimeSID, "guest_runtime": true}
			}
			w := postConversation(t, s, `{"prompt":"question","guest":{"tools":["lark_agent_reply"]}}`)
			if w.Code != http.StatusOK {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			var out struct {
				Session proto.Session `json:"session"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.Session.SessionID != runtimeSID {
				t.Fatalf("session_id = %q, want %q", out.Session.SessionID, runtimeSID)
			}
			if placeholderID == "" || placeholderID == runtimeSID {
				t.Fatalf("placeholderID = %q, want distinct registered UUID", placeholderID)
			}
			// Both the adopted runtime session and the placeholder stay registered with identical tools.
			for _, sid := range []string{runtimeSID, placeholderID} {
				tools, ok, err := s.guestOf(ctx, "mac", sid)
				if err != nil || !ok || !slices.Equal(tools, []string{"lark_agent_reply"}) {
					t.Fatalf("guestOf(%q) = (%v, %v, %v), want [lark_agent_reply]", sid, tools, ok, err)
				}
			}
			if got := s.guestEffectiveSession(ctx, "mac", placeholderID); got != runtimeSID {
				t.Fatalf("guestEffectiveSession(placeholder) = %q, want %q", got, runtimeSID)
			}
			if got := s.guestEffectiveSession(ctx, "mac", runtimeSID); got != runtimeSID {
				t.Fatalf("guestEffectiveSession(runtime) = %q, want %q", got, runtimeSID)
			}
			if got := s.guestEffectiveSession(ctx, "other-machine", placeholderID); got != placeholderID {
				t.Fatalf("guestEffectiveSession(other machine) = %q, want unchanged %q", got, placeholderID)
			}
			// Node MCP callbacks carrying either placeholderID or runtimeSID work and still refuse ungranted tools.
			for _, sid := range []string{placeholderID, runtimeSID} {
				raw, _ := json.Marshal(map[string]any{"assistant": true, "session_id": sid, "name": "lark_agent_reply", "args": map[string]any{}, "guest": true})
				res, handled, err := s.NodeRequest(ctx, "mac", "mcp.call", raw)
				if err != nil || !handled || res.(proto.ToolResult).IsError {
					t.Fatalf("allowed mcp.call(%s): res=%+v handled=%v err=%v", sid, res, handled, err)
				}
				rawBad, _ := json.Marshal(map[string]any{"assistant": true, "session_id": sid, "name": "lark_chats", "args": map[string]any{}, "guest": true})
				resBad, _, err := s.NodeRequest(ctx, "mac", "mcp.call", rawBad)
				if err != nil || !resBad.(proto.ToolResult).IsError {
					t.Fatalf("disallowed mcp.call(%s) was not refused: res=%+v err=%v", sid, resBad, err)
				}
			}
			// Dropping either side cleans up both placeholder and adopted runtime mirror without leaks.
			if err := s.guestDrop(ctx, runtimeSID); err != nil {
				t.Fatalf("guestDrop(runtimeSID): %v", err)
			}
			for _, sid := range []string{runtimeSID, placeholderID} {
				if _, ok, err := s.guestOf(ctx, "mac", sid); err != nil || ok {
					t.Fatalf("guestOf(%q) after guestDrop = (ok=%v, err=%v), want false", sid, ok, err)
				}
			}
		})
	}
	t.Run("mismatched session_id without guest_runtime is refused and drops placeholder", func(t *testing.T) {
		f, s, _ := guestService(t)
		placeholderID := ""
		f.assistantAnswer = func(a map[string]any) map[string]any {
			placeholderID, _ = a["new_session_id"].(string)
			return map[string]any{"session_id": "agy-unverified-1", "guest_runtime": false}
		}
		w := postConversation(t, s, `{"prompt":"question","guest":{"tools":["lark_agent_reply"]}}`)
		if w.Code == http.StatusOK || !strings.Contains(w.Body.String(), "the node did not start the guest under its registered session id") {
			t.Fatalf("expected mismatch refusal, got %d %s", w.Code, w.Body)
		}
		if placeholderID == "" {
			t.Fatal("expected placeholderID to be generated")
		}
		for _, sid := range []string{placeholderID, "agy-unverified-1"} {
			if _, ok, err := s.guestOf(context.Background(), "server", sid); err != nil || ok {
				t.Fatalf("guestOf(%q) = (ok=%v, err=%v), want false", sid, ok, err)
			}
		}
	})
	t.Run("empty session_id with guest_runtime=true is refused and drops placeholder", func(t *testing.T) {
		f, s, _ := guestService(t)
		placeholderID := ""
		f.assistantAnswer = func(a map[string]any) map[string]any {
			placeholderID, _ = a["new_session_id"].(string)
			return map[string]any{"session_id": "", "guest_runtime": true}
		}
		w := postConversation(t, s, `{"prompt":"question","guest":{"tools":["lark_agent_reply"]}}`)
		if w.Code == http.StatusOK || !strings.Contains(w.Body.String(), "the node did not start the guest under its registered session id") {
			t.Fatalf("expected empty session_id refusal, got %d %s", w.Code, w.Body)
		}
		if _, ok, err := s.guestOf(context.Background(), "server", placeholderID); err != nil || ok {
			t.Fatalf("guestOf(placeholder) = (ok=%v, err=%v), want false", ok, err)
		}
	})
}
func TestGuestAdoptRuntimeSecurityAndRollback(t *testing.T) {
	t.Run("refuses overwriting existing runtime session and keeps original intact", func(t *testing.T) {
		ft := newFleetTest(t)
		ft.f.hello.Assistant.MachineID = "mac"
		ft.f.settings = &Settings{MachineID: "mac"}
		ft.f.sessions["mac"] = nil
		s := ft.s
		setSettings(t, s, func(v *Settings) { v.ToolFolding = ptr(false) })
		s.SetExtensions(&guestExt{})
		ctx := context.Background()
		// Start guest A and adopt agy-live-1 with lark_chats.
		placeholderA := ""
		ft.f.assistantAnswer = func(a map[string]any) map[string]any {
			placeholderA, _ = a["new_session_id"].(string)
			return map[string]any{"session_id": "agy-live-1", "guest_runtime": true}
		}
		if w := postConversation(t, s, `{"prompt":"guest A","guest":{"tools":["lark_chats"]}}`); w.Code != http.StatusOK {
			t.Fatalf("guest A start: %d %s", w.Code, w.Body)
		}
		// Start guest B with different tools; node tries to hijack agy-live-1.
		placeholderB := ""
		ft.f.assistantAnswer = func(a map[string]any) map[string]any {
			placeholderB, _ = a["new_session_id"].(string)
			return map[string]any{"session_id": "agy-live-1", "guest_runtime": true}
		}
		w := postConversation(t, s, `{"prompt":"guest B","guest":{"tools":["lark_agent_reply"]}}`)
		if w.Code == http.StatusOK || !strings.Contains(w.Body.String(), "already claimed") {
			t.Fatalf("expected claimed-runtime refusal, got %d %s", w.Code, w.Body)
		}
		if placeholderB == "" || placeholderB == placeholderA {
			t.Fatalf("placeholderB = %q, want distinct from %q", placeholderB, placeholderA)
		}
		// Guest B's placeholder was dropped; guest A and agy-live-1 stay completely untouched.
		if _, ok, err := s.guestOf(ctx, "mac", placeholderB); err != nil || ok {
			t.Fatalf("guestOf(placeholderB) = (ok=%v, err=%v), want false", ok, err)
		}
		for _, sid := range []string{placeholderA, "agy-live-1"} {
			tools, ok, err := s.guestOf(ctx, "mac", sid)
			if err != nil || !ok || !slices.Equal(tools, []string{"lark_chats"}) {
				t.Fatalf("guestOf(%q) = (%v, %v, %v), want [lark_chats]", sid, tools, ok, err)
			}
		}
		if got := s.guestEffectiveSession(ctx, "mac", placeholderA); got != "agy-live-1" {
			t.Fatalf("guestEffectiveSession(placeholderA) = %q, want agy-live-1", got)
		}
		// Direct collision against a meeting room on another machine is also refused without clobbering it.
		if err := s.guestSetRoom(ctx, "other-mac", "meeting-room-1", "rec-1"); err != nil {
			t.Fatal(err)
		}
		if err := s.guestSet(ctx, "mac", "placeholder-c", []string{"lark_agent_reply"}); err != nil {
			t.Fatal(err)
		}
		if err := s.guestAdoptRuntime(ctx, "mac", "placeholder-c", "meeting-room-1"); err == nil || !strings.Contains(err.Error(), "already registered") {
			t.Fatalf("expected overwrite refusal for meeting room, got %v", err)
		}
		recID, isRoom, err := s.roomOf(ctx, "other-mac", "meeting-room-1")
		if err != nil || !isRoom || recID != "rec-1" {
			t.Fatalf("roomOf(meeting-room-1) = (%q, %v, %v), want preserved rec-1", recID, isRoom, err)
		}
		if got := s.guestEffectiveSession(ctx, "mac", "placeholder-c"); got != "placeholder-c" {
			t.Fatalf("guestEffectiveSession(placeholder-c) = %q, want unchanged placeholder-c", got)
		}
	})
	t.Run("refuses rebinding placeholder to a different runtime session and allows idempotent same-id adopt", func(t *testing.T) {
		ft := newFleetTest(t)
		s := ft.s
		ctx := context.Background()
		if err := s.guestSet(ctx, "mac", "placeholder-1", []string{"lark_agent_reply"}); err != nil {
			t.Fatal(err)
		}
		if err := s.guestAdoptRuntime(ctx, "mac", "placeholder-1", "agy-1"); err != nil {
			t.Fatal(err)
		}
		// Idempotent re-adoption of the same runtime session succeeds without writing to the store again.
		putsBefore, _ := ft.st.PutsAndRaw(guestsKey)
		if err := s.guestAdoptRuntime(ctx, "mac", "placeholder-1", "agy-1"); err != nil {
			t.Fatalf("idempotent guestAdoptRuntime failed: %v", err)
		}
		if putsAfter, _ := ft.st.PutsAndRaw(guestsKey); putsAfter != putsBefore {
			t.Fatalf("idempotent guestAdoptRuntime wrote store: puts %d -> %d", putsBefore, putsAfter)
		}
		// Rebinding to a different runtime session is refused and leaves no orphan.
		if err := s.guestAdoptRuntime(ctx, "mac", "placeholder-1", "agy-2"); err == nil || !strings.Contains(err.Error(), "already adopted") {
			t.Fatalf("expected rebind refusal, got %v", err)
		}
		if got := s.guestEffectiveSession(ctx, "mac", "placeholder-1"); got != "agy-1" {
			t.Fatalf("guestEffectiveSession(placeholder-1) = %q, want agy-1", got)
		}
		if _, ok, err := s.guestOf(ctx, "mac", "agy-1"); err != nil || !ok {
			t.Fatalf("guestOf(agy-1) = (ok=%v, err=%v), want true", ok, err)
		}
		if _, ok, err := s.guestOf(ctx, "mac", "agy-2"); err != nil || ok {
			t.Fatalf("guestOf(agy-2) = (ok=%v, err=%v), want false", ok, err)
		}
		// Chaining adoption off an already-adopted runtime session is refused.
		if err := s.guestAdoptRuntime(ctx, "mac", "agy-1", "agy-3"); err == nil || !strings.Contains(err.Error(), "already an adopted runtime session") {
			t.Fatalf("expected chain refusal, got %v", err)
		}
		if _, ok, err := s.guestOf(ctx, "mac", "agy-3"); err != nil || ok {
			t.Fatalf("guestOf(agy-3) = (ok=%v, err=%v), want false", ok, err)
		}
	})
	t.Run("rolls back in-memory state when save fails in guestAdoptRuntime and guestDrop", func(t *testing.T) {
		ft := newFleetTest(t)
		s := ft.s
		ctx := context.Background()
		if err := s.guestSet(ctx, "mac", "placeholder-rollback", []string{"lark_agent_reply"}); err != nil {
			t.Fatal(err)
		}
		if err := s.guestSet(ctx, "mac", "unadopted-guest", []string{"lark_chats"}); err != nil {
			t.Fatal(err)
		}
		// Save failure during guestAdoptRuntime rolls back RuntimeSession and the mirrored entry.
		ft.st.FailPuts(errors.New("disk full"))
		if err := s.guestAdoptRuntime(ctx, "mac", "placeholder-rollback", "agy-fail"); err == nil {
			t.Fatal("expected guestAdoptRuntime to fail when store write fails")
		}
		if got := s.guestEffectiveSession(ctx, "mac", "placeholder-rollback"); got != "placeholder-rollback" {
			t.Fatalf("guestEffectiveSession after failed adopt = %q, want placeholder-rollback", got)
		}
		if _, ok, err := s.guestOf(ctx, "mac", "agy-fail"); err != nil || ok {
			t.Fatalf("guestOf(agy-fail) after failed adopt = (ok=%v, err=%v), want false", ok, err)
		}
		// Succeed once writes recover, then verify guestDrop rolls back both halves when save fails.
		ft.st.FailPuts(nil)
		if err := s.guestAdoptRuntime(ctx, "mac", "placeholder-rollback", "agy-ok"); err != nil {
			t.Fatal(err)
		}
		ft.st.FailPuts(errors.New("database down"))
		if err := s.guestDrop(ctx, "agy-ok"); err == nil {
			t.Fatal("expected guestDrop(runtimeID) to fail when store write fails")
		}
		for _, sid := range []string{"placeholder-rollback", "agy-ok"} {
			tools, ok, err := s.guestOf(ctx, "mac", sid)
			if err != nil || !ok || !slices.Equal(tools, []string{"lark_agent_reply"}) {
				t.Fatalf("guestOf(%q) after failed drop(runtime) = (%v, %v, %v), want preserved", sid, tools, ok, err)
			}
		}
		if got := s.guestEffectiveSession(ctx, "mac", "placeholder-rollback"); got != "agy-ok" {
			t.Fatalf("guestEffectiveSession after failed drop(runtime) = %q, want agy-ok", got)
		}
		if err := s.guestDrop(ctx, "placeholder-rollback"); err == nil {
			t.Fatal("expected guestDrop(placeholder) to fail when store write fails")
		}
		for _, sid := range []string{"placeholder-rollback", "agy-ok"} {
			tools, ok, err := s.guestOf(ctx, "mac", sid)
			if err != nil || !ok || !slices.Equal(tools, []string{"lark_agent_reply"}) {
				t.Fatalf("guestOf(%q) after failed drop(placeholder) = (%v, %v, %v), want preserved", sid, tools, ok, err)
			}
		}
		// Empty id drop is a no-op and never wipes non-adopted guests.
		ft.st.FailPuts(nil)
		if err := s.guestDrop(ctx, ""); err != nil {
			t.Fatalf("guestDrop(\"\") = %v, want nil", err)
		}
		if _, ok, err := s.guestOf(ctx, "mac", "unadopted-guest"); err != nil || !ok {
			t.Fatalf("guestOf(unadopted-guest) after empty guestDrop = (ok=%v, err=%v), want true", ok, err)
		}
		// Dropping by placeholder once writes recover removes both halves and keeps unrelated guests.
		if err := s.guestDrop(ctx, "placeholder-rollback"); err != nil {
			t.Fatalf("guestDrop(placeholder): %v", err)
		}
		for _, sid := range []string{"placeholder-rollback", "agy-ok"} {
			if _, ok, err := s.guestOf(ctx, "mac", sid); err != nil || ok {
				t.Fatalf("guestOf(%q) after drop = (ok=%v, err=%v), want false", sid, ok, err)
			}
		}
		if _, ok, err := s.guestOf(ctx, "mac", "unadopted-guest"); err != nil || !ok {
			t.Fatalf("guestOf(unadopted-guest) = (ok=%v, err=%v), want true", ok, err)
		}
	})
	t.Run("concurrent adopt, lookup, and drop are race-free", func(t *testing.T) {
		ft := newFleetTest(t)
		s := ft.s
		ctx := context.Background()
		const n = 16
		var wg sync.WaitGroup
		for i := range n {
			placeholder := newGuestSessionID()
			runtimeSID := "agy-concurrent-" + placeholder[:8]
			if err := s.guestSet(ctx, "mac", placeholder, []string{"lark_agent_reply"}); err != nil {
				t.Fatalf("iter %d guestSet: %v", i, err)
			}
			wg.Add(3)
			go func() {
				defer wg.Done()
				_ = s.guestAdoptRuntime(ctx, "mac", placeholder, runtimeSID)
			}()
			go func() {
				defer wg.Done()
				_ = s.guestEffectiveSession(ctx, "mac", placeholder)
				_, _, _ = s.guestOf(ctx, "mac", runtimeSID)
			}()
			go func() {
				defer wg.Done()
				_ = s.guestDrop(ctx, placeholder)
			}()
		}
		wg.Wait()
	})
}
