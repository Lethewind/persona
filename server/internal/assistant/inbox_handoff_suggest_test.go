//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func seedHandoffTargets(t *testing.T, s *Service, f *fakeHub, includeProcessing bool, extraLeaders ...string) {
	t.Helper()
	setSettings(t, s, func(v *Settings) { v.Main, v.Leaders = "m1", append([]string{"lead-1", "lead-arch"}, extraLeaders...) })
	s.directions.mu.Lock()
	s.directions.loaded = true
	s.directions.m = map[string]*direction{
		"lead-1":    {MachineID: "server", Name: "Release Ops", By: directionByUser, At: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
		"lead-arch": {MachineID: "server", Name: "Old Direction", By: directionByUser, At: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)},
	}
	s.directions.mu.Unlock()
	sess := []proto.Session{
		{SessionID: "m1", Assistant: true, Title: "Main", Status: proto.StatusIdle},
		{SessionID: "lead-1", Assistant: true, Title: "Release Ops", Status: proto.StatusIdle},
		{SessionID: "lead-arch", Assistant: true, Title: "Old Direction", Status: proto.StatusIdle},
		{SessionID: "task-chat-1", Assistant: true, Title: "Login fix chat", Status: proto.StatusIdle},
		{SessionID: "side-1", Assistant: true, Title: "Random side chat", Status: proto.StatusIdle},
		{SessionID: "agent-1", Assistant: false, Title: "Coding agent", Status: proto.StatusIdle},
	}
	if includeProcessing {
		sess = append([]proto.Session{{SessionID: "s1", Assistant: true, Origin: OriginInbox, Status: proto.StatusWorking}}, sess...)
	}
	f.setSessions("server", sess...)
	if _, err := s.setArchived(context.Background(), "server", "lead-arch", true, titleByUser); err != nil {
		t.Fatalf("archive lead-arch: %v", err)
	}
	putTodo(s, Todo{ID: "todo_1", Title: "Fix login crash", Origin: "task-chat-1"})
}

func handoffSuggestHub(t *testing.T) (*inboxHub, *extensionLark, *InboxItem) {
	t.Helper()
	h, lark, it := handledHub(t)
	seedHandoffTargets(t, h.Service, h.f, true)
	h.Service.inbox.mu.Lock()
	it.Agent.TodoID = "todo_1"
	h.Service.inbox.mu.Unlock()
	return h, lark, it
}

func chainKindCount(it *InboxItem, kind string) int {
	n := 0
	for _, e := range it.Chain {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

func TestInboxSuggestHandoffEligibleTargetsWaitForConfirmation(t *testing.T) {
	for _, tc := range []struct{ name, session, wantTitle, wantChain string }{
		{"main", "m1", "Main", "助手建议交给 Persona 主对话"},
		{"leader", "lead-1", "Release Ops", "助手建议交给「Release Ops」"},
		{"linked_task", "task-chat-1", "Login fix chat", "助手建议交给「Login fix chat」"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, it := handoffSuggestHub(t)
			out, err := suggestTool(t, h, `{"kind":"handoff","machine":"server","session":"`+tc.session+`","text":"Follow up with the customer","note":"Belongs to existing work","recap":"Customer asked for status"}`)
			if err != nil || !strings.Contains(out, "nothing goes out until they confirm") || len(sendOnces(h.f)) != 0 {
				t.Fatalf("suggest %s: out=%q err=%v sent=%d", tc.session, out, err, len(sendOnces(h.f)))
			}
			h.Service.inbox.mu.Lock()
			l, handoffs, last := it.listed(), len(it.Handoffs), it.Chain[len(it.Chain)-1]
			h.Service.inbox.mu.Unlock()
			if handoffs != 0 || l.Suggestion == nil || l.Suggestion.Kind != SuggestHandoff || l.Suggestion.MachineID != "server" ||
				l.Suggestion.SessionID != tc.session || l.Suggestion.TargetTitle != tc.wantTitle || l.Suggestion.Text != "Follow up with the customer" ||
				l.Suggestion.Conversation != nil || l.Status != StatusAction || l.Now != NowConfirmHandoff ||
				last.Kind != ChainHandling || last.Text != tc.wantChain || last.Link == nil || last.Link.SessionID != "s1" {
				t.Fatalf("listed=%+v handoffs=%d last=%+v", l, handoffs, last)
			}
		})
	}
}

func TestInboxSuggestHandoffRefusesIneligibleTargets(t *testing.T) {
	h, _, it := handoffSuggestHub(t)
	setSettings(t, h.Service, func(v *Settings) { v.Leaders = append(v.Leaders, "lead-node-arch", "lead-deleted", "dir_outside") })
	h.Service.directions.mu.Lock()
	h.Service.directions.m["lead-node-arch"] = &direction{MachineID: "server", Name: "Node Archived", By: directionByUser}
	h.Service.directions.m["lead-deleted"] = &direction{MachineID: "server", Name: "Deleted Leader", By: directionByUser}
	h.Service.directions.m["dir_outside"] = &direction{Name: "Outside", By: directionByUser, Outside: &directionOutside{MachineID: "server", SessionID: "agent-1"}}
	h.Service.directions.mu.Unlock()
	deletedRow := proto.Session{SessionID: "lead-deleted", Assistant: true, Title: "Deleted"}
	deletedRow.SetDeleted(true)
	h.f.mu.Lock()
	h.f.sessions["server"] = append(h.f.sessions["server"], proto.Session{SessionID: "lead-node-arch", Assistant: true, Archived: true, Title: "Node Archived"}, deletedRow)
	h.f.mu.Unlock()

	for _, tc := range []struct{ name, args, wantErr string }{
		{"missing session", `{"kind":"handoff","machine":"server","text":"Note"}`, "requires both machine and session"},
		{"missing machine", `{"kind":"handoff","session":"m1","text":"Note"}`, "requires both machine and session"},
		{"session on reply", `{"kind":"reply","session":"m1","text":"Hi"}`, "kind handoff or agent only"},
		{"session on recap", `{"recap":"Updated","session":"m1"}`, "kind handoff or agent only"},
		{"archived in settings", `{"kind":"handoff","machine":"server","session":"lead-arch","text":"Note"}`, "archived"},
		{"archived on node", `{"kind":"handoff","machine":"server","session":"lead-node-arch","text":"Note"}`, "archived"},
		{"deleted", `{"kind":"handoff","machine":"server","session":"lead-deleted","text":"Note"}`, "deleted"},
		{"unknown conversation", `{"kind":"handoff","machine":"server","session":"does-not-exist","text":"Note"}`, "was not found"},
		{"other manager machine", `{"kind":"handoff","machine":"other-manager-box","session":"m1","text":"Note"}`, "not on this manager"},
		{"non-assistant session", `{"kind":"handoff","machine":"server","session":"agent-1","text":"Note"}`, "not an eligible assistant conversation"},
		{"unrelated side chat", `{"kind":"handoff","machine":"server","session":"side-1","text":"Note"}`, "not an eligible handoff target"},
		{"self processing chat", `{"kind":"handoff","machine":"server","session":"s1","text":"Note"}`, "own Inbox processing conversation"},
		{"outside direction", `{"kind":"handoff","machine":"server","session":"dir_outside","text":"Note"}`, "was not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := suggestTool(t, h, tc.args); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
			h.Service.inbox.mu.Lock()
			g, hs := it.Suggestion, len(it.Handoffs)
			h.Service.inbox.mu.Unlock()
			if g != nil || hs != 0 {
				t.Fatalf("refused call mutated item: suggestion=%+v handoffs=%d", g, hs)
			}
		})
	}
	h.Service.inbox.mu.Lock()
	it.Handoffs = []InboxHandoff{{MachineID: "server", SessionID: "m1", At: time.Now().UTC()}}
	h.Service.inbox.mu.Unlock()
	if _, err := mainSuggest(h, "m1", `{"item":"lark:f1:100","kind":"handoff","machine":"server","session":"lead-1","text":"Pass on"}`); err == nil || !strings.Contains(err.Error(), "processes the item") {
		t.Fatalf("handed-off conversation proposing handoff: %v", err)
	}
	h.Service.inbox.mu.Lock()
	it.Handoffs = nil
	h.Service.inbox.mu.Unlock()
	doneAt := time.Now().UTC()
	putTodo(h.Service, Todo{ID: "todo_1", Title: "Fix login crash", Origin: "task-chat-1", DoneAt: &doneAt})
	if _, err := suggestTool(t, h, `{"kind":"handoff","machine":"server","session":"task-chat-1","text":"Still about login"}`); err == nil || !strings.Contains(err.Error(), "not an eligible handoff target") {
		t.Fatalf("closed task conversation: %v", err)
	}
	if _, err := suggestTool(t, h, `{"kind":"handoff","machine":"server","session":"lead-1","text":"Take this over"}`); err != nil {
		t.Fatalf("recovery to leader failed: %v", err)
	}
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"On it, will follow up shortly."}`); err != nil {
		t.Fatalf("fallback to reply failed: %v", err)
	}
}

func TestInboxSuggestHandoffConfirmDeliversAndAllowsWriteBack(t *testing.T) {
	for _, tc := range []struct{ name, session, wantChainText, wantState string }{
		{"main", "m1", "交给了 Persona 主对话", HandlingDone},
		{"leader", "lead-1", "交给了「Release Ops」", HandlingDone},
		{"task", "task-chat-1", "交给了「Login fix chat」", HandlingWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, lark, it := handoffSuggestHub(t)
			if _, err := suggestTool(t, h, `{"kind":"handoff","machine":"server","session":"`+tc.session+`","text":"Original handoff note","recap":"Needs owner team"}`); err != nil {
				t.Fatalf("propose: %v", err)
			}
			if code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`, roleAnswer); code != 403 || len(sendOnces(h.f)) != 0 {
				t.Fatalf("answer-only confirm: %d %v sent=%d", code, out, len(sendOnces(h.f)))
			}
			code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm","text":"Edited handoff note","client_id":"`+handoffClient+`"}`)
			if code != 200 || out["suggestion"] != nil || out["done_at"] != nil {
				t.Fatalf("confirm: %d %v", code, out)
			}
			sent := sendOnces(h.f)
			if len(sent) != 1 || sent[0]["session_id"] != tc.session || sent[0]["client_msg_id"] != handoffClient {
				t.Fatalf("send_once = %+v", sent)
			}
			text, _ := sent[0]["text"].(string)
			if _, after, _ := strings.Cut(text, "</persona-context>"); !strings.Contains(text, `item: "lark:f1:100"`) || after != "\nEdited handoff note" {
				t.Fatalf("handoff message:\n%s", text)
			}
			hs, _ := out["handoffs"].([]any)
			if len(hs) != 1 || hs[0].(map[string]any)["machine_id"] != "server" || hs[0].(map[string]any)["session_id"] != tc.session || hs[0].(map[string]any)["op"] != nil {
				t.Fatalf("listed handoffs = %v", hs)
			}
			h.Service.inbox.mu.Lock()
			handlingState := it.Handling.State
			var handedEntry, confirmedEntry *InboxChainEntry
			for i := range it.Chain {
				e := &it.Chain[i]
				if e.Kind == ChainConfirmed {
					confirmedEntry = e
				}
				if e.Kind == ChainHandling && e.Link != nil && e.Link.SessionID == tc.session {
					handedEntry = e
				}
			}
			h.Service.inbox.mu.Unlock()
			if handlingState != tc.wantState || confirmedEntry == nil || !confirmedEntry.Edited || confirmedEntry.Detail != "Edited handoff note" ||
				handedEntry == nil || handedEntry.Text != tc.wantChainText || handedEntry.Link.MachineID != "server" {
				t.Fatalf("state=%q want=%q confirmed=%+v handed=%+v", handlingState, tc.wantState, confirmedEntry, handedEntry)
			}
			if code, stale := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`); code != 409 || stale["code"] != "suggestion_stale" || len(sendOnces(h.f)) != 1 {
				t.Fatalf("stale confirm: %d %v sent=%d", code, stale, len(sendOnces(h.f)))
			}
			toldCh := make(chan string, 4)
			h.f.mu.Lock()
			h.f.onSend = func(_ *fakeHub, p map[string]any) {
				if p["session_id"] == tc.session {
					if msg, _ := p["text"].(string); msg != "" {
						select {
						case toldCh <- msg:
						default:
						}
					}
				}
			}
			h.f.mu.Unlock()
			if wbOut, err := mainSuggest(h, tc.session, `{"item":"lark:f1:100","kind":"reply","text":"Fixed in next release.","note":"Checked with team","recap":"Target handled it"}`); err != nil || !strings.Contains(wbOut, "told here") {
				t.Fatalf("write-back suggest: %q %v", wbOut, err)
			}
			if cards := handoffCards(t, h, tc.session); len(cards) != 1 || cards[0].Kind != SuggestReply || cards[0].Text != "Fixed in next release." {
				t.Fatalf("write-back cards: %+v", cards)
			}
			if code, res := suggestionCall(t, h, it.ID, `{"version":2,"action":"confirm"}`); code != 200 || res["done_by"] != "replied" || len(lark.got) != 1 || lark.got[0].Text != "Fixed in next release." {
				t.Fatalf("confirm write-back: %d %v lark=%+v", code, res, lark.got)
			}
			select {
			case note := <-toldCh:
				if !strings.Contains(note, `item: "lark:f1:100"`) {
					t.Fatalf("target notice missing item id:\n%s", note)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("target %s was not notified", tc.session)
			}
		})
	}
}

func TestInboxSuggestHandoffConfirmFailsIfTargetArchivedOrSendFails(t *testing.T) {
	t.Run("archived before confirmation", func(t *testing.T) {
		h, _, it := handoffSuggestHub(t)
		if _, err := suggestTool(t, h, `{"kind":"handoff","machine":"server","session":"lead-1","text":"Please take this"}`); err != nil {
			t.Fatal(err)
		}
		if _, err := h.Service.setArchived(context.Background(), "server", "lead-1", true, titleByUser); err != nil {
			t.Fatal(err)
		}
		if code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`); code != 409 || out["code"] != "handoff_target_unavailable" || len(sendOnces(h.f)) != 0 {
			t.Fatalf("confirm archived target: %d %v", code, out)
		}
		h.Service.inbox.mu.Lock()
		defer h.Service.inbox.mu.Unlock()
		if len(it.Handoffs) != 0 || it.Handling.State != HandlingFailed || chainKindCount(it, ChainConfirmed) != 0 {
			t.Fatalf("handoffs=%d handling=%q confirmed=%d", len(it.Handoffs), it.Handling.State, chainKindCount(it, ChainConfirmed))
		}
	})
	t.Run("send failure records no handoff", func(t *testing.T) {
		h, _, it := handoffSuggestHub(t)
		if _, err := suggestTool(t, h, `{"kind":"handoff","machine":"server","session":"lead-1","text":"Please take this"}`); err != nil {
			t.Fatal(err)
		}
		h.f.mu.Lock()
		h.f.failSendOnce = map[string]error{"server/lead-1": errors.New("node offline")}
		h.f.mu.Unlock()
		code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`)
		if code != 502 || out["code"] != "internal" || out["item"] == nil {
			t.Fatalf("confirm failed send: %d %v", code, out)
		}
		h.Service.inbox.mu.Lock()
		defer h.Service.inbox.mu.Unlock()
		if len(it.Handoffs) != 0 || it.Handling.State != HandlingFailed || chainKindCount(it, ChainConfirmed) != 1 {
			t.Fatalf("handoffs=%d handling=%q confirmed=%d", len(it.Handoffs), it.Handling.State, chainKindCount(it, ChainConfirmed))
		}
	})
}

func TestInboxSuggestHandoffRecoverableFailurePreservesCardAndRetries(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{"busy", &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "working", Data: json.RawMessage(`{"delivered":"none"}`)}, 409, assistantwire.CodeConversationBusy},
		{"node_restarting_no_data", &rpc.Error{Code: "node_restarting", Message: "restarting"}, 409, "node_restarting"},
		{"runtime_away_no_data", &rpc.Error{Code: "runtime_away", Message: "away"}, 409, "runtime_away"},
		{"conversation_busy_no_data", &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "working"}, 409, assistantwire.CodeConversationBusy},
		{"offline", apierr.ErrOffline, 503, "node_unreachable"},
		{"no_device_raw", ErrNoDevice, 503, "node_unreachable"},
		{"no_device_bus", busError(&rpc.Error{Code: assistantwire.CodeNoDevice, Message: "missing"}), 503, "node_unreachable"},
		{"reconnecting", apierr.ErrReconnecting, 503, "node_reconnecting"},
		{"suspended", rpc.ErrSuspended, 503, "node_reconnecting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, it := handoffSuggestHub(t)
			if _, err := suggestTool(t, h, `{"kind":"handoff","machine":"server","session":"lead-1","text":"Please take this"}`); err != nil {
				t.Fatal(err)
			}
			h.f.mu.Lock()
			h.f.failSendOnce = map[string]error{"server/lead-1": tc.err}
			h.f.mu.Unlock()
			code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm","text":"Edited retry"}`)
			itemMap, _ := out["item"].(map[string]any)
			if code != tc.wantStatus || out["code"] != tc.wantCode || out["delivered"] != "none" || out["retryable"] != true || itemMap == nil || itemMap["suggestion"] == nil {
				t.Fatalf("recoverable %s: %d %v", tc.name, code, out)
			}
			// Verify listMemo stays fresh after recovery without saveInbox.
			w := httptest.NewRecorder()
			h.routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil))
			if w.Code != 200 {
				t.Fatalf("GET inbox after recovery: %d", w.Code)
			}
			h.Service.inbox.mu.Lock()
			sug, state, confirmed, failed, hs := it.Suggestion, it.Handling.State, chainKindCount(it, ChainConfirmed), chainKindCount(it, ChainFailed), len(it.Handoffs)
			h.Service.inbox.mu.Unlock()
			if sug == nil || sug.Version != 1 || state == HandlingFailed || confirmed != 0 || failed != 0 || hs != 0 {
				t.Fatalf("after %s: sug=%+v state=%q confirmed=%d failed=%d handoffs=%d", tc.name, sug, state, confirmed, failed, hs)
			}
			// Clearing the transient refusal lets the exact same card succeed cleanly with one ChainConfirmed.
			h.f.mu.Lock()
			h.f.failSendOnce = nil
			h.f.mu.Unlock()
			if code, res := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm","text":"Edited retry"}`); code != 200 || res["suggestion"] != nil {
				t.Fatalf("retry after %s: %d %v", tc.name, code, res)
			}
			h.Service.inbox.mu.Lock()
			confirmed, hs = chainKindCount(it, ChainConfirmed), len(it.Handoffs)
			h.Service.inbox.mu.Unlock()
			if confirmed != 1 || hs != 1 {
				t.Fatalf("after retry: confirmed=%d handoffs=%d", confirmed, hs)
			}
		})
	}
	t.Run("concurrent_instruct_prevents_card_resurrection", func(t *testing.T) {
		h, _, it := handoffSuggestHub(t)
		if _, err := suggestTool(t, h, `{"kind":"handoff","machine":"server","session":"lead-1","text":"Please take this"}`); err != nil {
			t.Fatal(err)
		}
		h.f.answerNode(DeviceSessionSendOnce, func(string, json.RawMessage) (any, error) {
			h.f.mu.Unlock()
			defer h.f.mu.Lock()
			if code, out := suggestionCall(t, h, it.ID, `{"version":0,"action":"instruct","text":"Handle differently"}`); code != 200 {
				t.Errorf("concurrent instruct: %d %v", code, out)
			}
			return nil, &rpc.Error{Code: "node_restarting", Message: "restarting"}
		})
		if code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`); code != 409 || out["code"] != "node_restarting" {
			t.Fatalf("handoff confirm during instruct: %d %v", code, out)
		}
		h.Service.inbox.mu.Lock()
		defer h.Service.inbox.mu.Unlock()
		if it.Suggestion != nil || it.ReplyInstruction == nil || it.Handling.State != HandlingLooking {
			t.Fatalf("resurrected card across instruct: sug=%+v instr=%+v state=%q", it.Suggestion, it.ReplyInstruction, it.Handling.State)
		}
	})
}

func TestInboxSuggestHandoffPermanentOrInDoubtFailures(t *testing.T) {
	for _, tc := range []struct {
		name          string
		err           error
		wantStatus    int
		wantCode      string
		wantDelivered string
		wantConfirmed int
	}{
		{"deleted", db.ErrConversationDeleted, 410, "conversation_deleted", "none", 0},
		{"not_found", &rpc.Error{Code: proto.CodeNotFound, Message: "missing", Data: json.RawMessage(`{"delivered":"none"}`)}, 404, proto.CodeNotFound, "none", 0},
		{"busy_unknown_delivered", &rpc.Error{Code: "busy", Message: "uncertain", Data: json.RawMessage(`{"delivered":"unknown"}`)}, 502, assistantwire.CodeAssistantInDoubt, "unknown", 1},
		{"channel_in_doubt", &rpc.Error{Code: assistantwire.CodeChannelSendInDoubt, Message: "cut off", Data: json.RawMessage(`{"delivered":"unknown"}`)}, 502, assistantwire.CodeAssistantInDoubt, "unknown", 1},
		{"mid_flight_closed", rpc.ErrClosed, 502, "node_unreachable", "unknown", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, it := handoffSuggestHub(t)
			if _, err := suggestTool(t, h, `{"kind":"handoff","machine":"server","session":"lead-1","text":"Please take this"}`); err != nil {
				t.Fatal(err)
			}
			h.f.mu.Lock()
			h.f.failSendOnce = map[string]error{"server/lead-1": tc.err}
			h.f.mu.Unlock()
			code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`)
			itemMap, _ := out["item"].(map[string]any)
			if code != tc.wantStatus || out["code"] != tc.wantCode || out["delivered"] != tc.wantDelivered ||
				out["retryable"] != false || itemMap == nil || itemMap["suggestion"] != nil {
				t.Fatalf("%s: %d %v", tc.name, code, out)
			}
			h.Service.inbox.mu.Lock()
			state, confirmed, hs := it.Handling.State, chainKindCount(it, ChainConfirmed), len(it.Handoffs)
			h.Service.inbox.mu.Unlock()
			if state != HandlingFailed || confirmed != tc.wantConfirmed || hs != 0 {
				t.Fatalf("%s: state=%q confirmed=%d handoffs=%d", tc.name, state, confirmed, hs)
			}
		})
	}
}

func TestInboxProcessingConversationCannotDelegateDirectly(t *testing.T) {
	h, _, it := handoffSuggestHub(t)
	ctx := context.Background()
	h.Service.origins.mu.Lock()
	h.Service.origins.loaded = true
	h.Service.origins.m = map[string]*convOrigin{"s1": {MachineID: "server", Origin: OriginInbox, Ref: it.ID, At: time.Now().UTC()}}
	h.Service.origins.mu.Unlock()
	for _, denied := range []string{"conversation_send", "agent_start", "schedule_followup", "schedule_routine"} {
		res := h.Service.tool(ctx, ToolCall{MachineID: "server", SessionID: "s1", Name: denied, Arguments: json.RawMessage(`{}`)})
		if !res.IsError || !strings.Contains(res.Content[0].Text, "inbox_suggest") {
			t.Fatalf("%s not refused with inbox_suggest: %+v", denied, res)
		}
	}
	args := `{"kind":"handoff","machine":"server","session":"lead-1","text":"Hand off via suggestion"}`
	h.Service.inbox.mu.Lock()
	turn := it.Agent.ProcessingTurn
	h.Service.inbox.mu.Unlock()
	if turn != "" {
		args = `{"processing_turn":"` + turn + `","kind":"handoff","machine":"server","session":"lead-1","text":"Hand off via suggestion"}`
	}
	if res := h.Service.tool(ctx, ToolCall{MachineID: "server", SessionID: "s1", Name: "inbox_suggest", Arguments: json.RawMessage(args)}); res.IsError || len(sendOnces(h.f)) != 0 {
		t.Fatalf("inbox_suggest handoff: res=%+v sent=%d", res, len(sendOnces(h.f)))
	}
}

func TestInboxProcessingPromptListsEligibleHandoffTargets(t *testing.T) {
	h := agentHub(t)
	h.enableTwin()
	h.f.hello.Locale, h.f.hello.Owner = "en", "Example owner"
	seedHandoffTargets(t, h.Service, h.f, false, "dir_outside")
	h.Service.directions.mu.Lock()
	h.Service.directions.m["dir_outside"] = &direction{Name: "Outside", By: directionByUser, Outside: &directionOutside{MachineID: "server", SessionID: "agent-1"}}
	h.Service.directions.mu.Unlock()
	it := actionItem("lark:f1:55", time.Now())
	it.Agent = &InboxAgent{State: AgentQueued, Task: "Check release question", TodoID: "todo_1"}
	h.Service.inbox.items[it.ID] = it
	h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
	promptText, _ := h.f.lastSend(t)["text"].(string)
	for _, want := range []string{"Eligible existing conversations for kind handoff", "[main] Main (machine: server, session: m1)", "[leader] Release Ops (machine: server, session: lead-1)", "[task] Login fix chat (machine: server, session: task-chat-1)", "kind handoff:"} {
		if !strings.Contains(promptText, want) {
			t.Errorf("processing prompt missing %q:\n%s", want, promptText)
		}
	}
	for _, unwanted := range []string{"lead-arch", "dir_outside", "side-1", "agent-1"} {
		if strings.Contains(promptText, unwanted) {
			t.Errorf("processing prompt leaked ineligible target %q:\n%s", unwanted, promptText)
		}
	}
}

func TestInboxHandoffTargetUsesTransferredTaskSupervisor(t *testing.T) {
	h, _, it := handoffSuggestHub(t)
	h.f.mu.Lock()
	h.f.sessions["server"] = append(h.f.sessions["server"], proto.Session{SessionID: "sup-chat-2", Assistant: true, Title: "Transferred owner", Status: proto.StatusIdle})
	h.f.mu.Unlock()
	putTodo(h.Service, Todo{ID: "todo_1", Title: "Fix login crash", Origin: "task-chat-1", Supervision: &Supervision{Supervisor: "sup-chat-2", SupervisorSource: "transfer"}})
	var sessions []string
	for _, tgt := range h.Service.inboxPromptHandoffTargets(context.Background(), "todo_1") {
		sessions = append(sessions, tgt.Role+":"+tgt.Session)
	}
	if got := strings.Join(sessions, ","); !strings.Contains(got, "task:sup-chat-2") || !strings.Contains(got, "task:task-chat-1") {
		t.Fatalf("targets = %q", got)
	}
	if _, err := suggestTool(t, h, `{"kind":"handoff","machine":"server","session":"sup-chat-2","text":"Transfer update"}`); err != nil {
		t.Fatalf("suggest transferred supervisor: %v", err)
	}
	h.Service.inbox.mu.Lock()
	g := it.Suggestion
	h.Service.inbox.mu.Unlock()
	if g == nil || g.SessionID != "sup-chat-2" || g.TargetTitle != "Transferred owner" {
		t.Fatalf("suggestion = %+v", g)
	}
}

func TestInboxHandoffGoldenTargetsLanguages(t *testing.T) {
	targets := []prompts.InboxHandoffTarget{{Machine: "server", Session: "m1", Role: "main", Title: "Main"}, {Machine: "server", Session: "lead-1", Role: "leader", Title: "Release Ops"}}
	for _, locale := range []string{"", "zh-Hans", "en", "ja"} {
		lang := answerLanguage(locale)
		out := prompts.RenderInboxAgent(prompts.InboxAgent{Language: lang, Owner: "Example owner", EventID: "lark:f1:1", Title: "Release question", Item: prompts.InboxItem{Language: lang, Kind: "dm", Context: "Is it ready?"}, HandoffTargets: targets})
		if !strings.Contains(out, "machine: server, session: m1") || !strings.Contains(out, "machine: server, session: lead-1") {
			t.Fatalf("locale %q missing target coordinates:\n%s", locale, out)
		}
	}
}

func TestInboxSuggestHandoffSurvivesReload(t *testing.T) {
	h, _, it := handoffSuggestHub(t)
	if _, err := suggestTool(t, h, `{"kind":"handoff","machine":"server","session":"lead-1","text":"Keep across restart","recap":"Persisted recap"}`); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.mu.Lock()
	h.Service.inbox.items = map[string]*InboxItem{}
	h.Service.inbox.loaded.Store(false)
	h.Service.inbox.mu.Unlock()
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.mu.Lock()
	reloaded := h.Service.inbox.items[it.ID]
	h.Service.inbox.mu.Unlock()
	if reloaded == nil || reloaded.Suggestion == nil || reloaded.Suggestion.Kind != SuggestHandoff || reloaded.Suggestion.MachineID != "server" ||
		reloaded.Suggestion.SessionID != "lead-1" || reloaded.Suggestion.TargetTitle != "Release Ops" || reloaded.Suggestion.Text != "Keep across restart" {
		t.Fatalf("reloaded suggestion = %+v", reloaded)
	}
	if code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`); code != 200 {
		t.Fatalf("confirm after reload: %d %v", code, out)
	}
	if sent := sendOnces(h.f); len(sent) != 1 || sent[0]["session_id"] != "lead-1" {
		t.Fatalf("sent after reload = %+v", sent)
	}
}
