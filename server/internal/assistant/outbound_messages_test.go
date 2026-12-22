//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func messageTestGrant(scenario string) StandingAuthorization {
	return StandingAuthorization{ID: "sa_messages", Actions: []string{"send"}, Conditions: []string{}, Quote: "Send updates in the example group.",
		Source: "settings", GrantedAt: time.Now().UTC(), Reversible: true,
		Messages: &MessageAuthorization{Channel: "larkcli", Target: "oc_example_group", Scenario: scenario, Identity: "bot"}}
}

func putMessageGrant(t *testing.T, st Store, scenario string) {
	t.Helper()
	if err := st.PutSetting(context.Background(), standingAuthorizationsKey, StandingAuthorizations{
		Revision: 1, Authorizations: []StandingAuthorization{messageTestGrant(scenario)},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOutboundMessageAndAgentTransferRemainAssistantTools(t *testing.T) {
	s := newTestService(t, newFakeHub())
	tools := s.Tools(context.Background())
	for _, name := range []string{"message_send", "agent_transfer"} {
		count := 0
		for _, tool := range tools {
			if tool.Name == name {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("assistant catalog has %d entries for %s, want exactly one", count, name)
		}
		for _, tool := range s.AgentTools() {
			if tool.Name == name {
				t.Fatalf("%s must not be exposed to ordinary agents", name)
			}
		}
	}
}

func TestOutboundPromptsFitExistingBudget(t *testing.T) {
	raw, err := os.ReadFile(promptSizeBaseline)
	if err != nil {
		t.Fatal(err)
	}
	var baseline map[string]int
	if err := json.Unmarshal(raw, &baseline); err != nil {
		t.Fatal(err)
	}
	limit := 0
	for key, size := range baseline {
		if !strings.HasPrefix(key, fixedPrefixKey) { // sums of the other pieces
			limit += size
		}
	}

	sizes := promptSizePieces(t)
	// Measure live sources too: stale goldens must not hide a newly added tool or longer instructions.
	tool, err := json.Marshal(toolsNamed([]string{"message_send"})[0])
	if err != nil {
		t.Fatal(err)
	}
	sizes["mcp_tools.assistant#message_send"] = len(tool)
	s := newTestService(t, claudeMDHub(Device{ID: "server", Name: "服务器", Kind: "local"}))
	s.knowledge = newKnowledge(s, &knowledge.Options{Dir: "<hub>/data"})
	total := len(s.claudeMD(context.Background(), "server", true))
	for key, size := range sizes {
		if !strings.HasPrefix(key, "assistant_claude_md.lark_cli#") && !strings.HasPrefix(key, fixedPrefixKey) {
			total += size
		}
	}
	t.Logf("prompt footprint: %d bytes; existing budget: %d bytes", total, limit)
	if total > limit {
		t.Fatalf("outbound prompts exceed the unchanged budget by %d bytes", total-limit)
	}
}

func TestOutboundScopeIsStructuredAndConservative(t *testing.T) {
	grant := messageTestGrant("inbox_reply")
	if err := checkStandingGrant(grant); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*StandingAuthorization){
		func(g *StandingAuthorization) { g.Messages.Channel = "other" },
		func(g *StandingAuthorization) { g.Messages.Target = "oc_example_*" },
		func(g *StandingAuthorization) { g.Messages.Target = "oc_example_group:thread:other" },
		func(g *StandingAuthorization) { g.Messages.Scenario = "anything" },
		func(g *StandingAuthorization) { g.Messages.Identity = "auto" },
		func(g *StandingAuthorization) { g.Actions = []string{"send", "delete"} },
		func(g *StandingAuthorization) { g.Conditions = []string{"safe messages only"} },
		func(g *StandingAuthorization) { g.MachineID = "computer" },
		func(g *StandingAuthorization) { g.Directory = "/code/example" },
		func(g *StandingAuthorization) { g.Reversible = false },
	} {
		g := messageTestGrant("inbox_reply")
		mutate(&g)
		if checkStandingGrant(g) == nil {
			t.Fatalf("unsafe grant accepted: %+v / %+v", g, g.Messages)
		}
	}
}

func TestOutboundInboxAutomaticSendAndRevocation(t *testing.T) {
	ctx := context.Background()
	h, st, c, it := outboundTestHub(t)
	// Hold the handling pass the send's background delivery schedules, so it cannot move the item under the test.
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)
	putMessageGrant(t, st, "inbox_reply")
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"The example update is ready."}`); err != nil {
		t.Fatal(err)
	}
	if len(c.got) != 1 || c.got[0].Text != "The example update is ready." || c.identities[0] != "bot" {
		t.Fatalf("approved suggestion did not send as bot: %+v %v", c.got, c.identities)
	}
	if len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), `"authorization_id":"sa_messages"`) ||
		!strings.Contains(string(st.audit[0].LetThrough), `"outcome":"sent"`) || !strings.Contains(string(st.audit[0].Target), "oc_example_group") {
		t.Fatalf("missing exact audit: %+v", st.audit)
	}
	// The send tells the conversation in the background (tellSoon), and that prompt opens its next processing turn.
	// The later suggestion below belongs to that turn: finish the delivery first; the item's delivery lock waits for
	// one already under way.
	h.Service.deliverNotes(ctx, it)
	if w := serve(h.Service, "DELETE", "/api/v1/assistant/standing-authorizations/sa_messages", ""); w.Code != 200 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	h.Service.inbox.mu.Lock()
	it.Agent.State = AgentRunning
	h.Service.inbox.mu.Unlock()
	if _, err := suggestTool(t, h, `{"kind":"reply","text":"A later update must wait."}`); err != nil {
		t.Fatal(err)
	}
	if len(c.got) != 1 || currentSuggestion(it) == nil {
		t.Fatal("revoked grant still sent, or manual draft disappeared")
	}
	if grants, err := h.Service.standingForDirectory(ctx, "", "/code/example"); err != nil || len(grants) != 0 {
		t.Fatalf("message scope leaked into repository grants: %+v %v", grants, err)
	}
}

func TestOutboundInboxDefaultsAndScopeMismatchesStayManual(t *testing.T) {
	for _, tc := range []string{"default", "wrong chat", "wrong scenario", "changed identity", "handback", "document changes", "repository send"} {
		t.Run(tc, func(t *testing.T) {
			h, st, c, it := outboundTestHub(t)
			g := messageTestGrant("inbox_reply")
			body := `{"kind":"reply","text":"An example reply."}`
			switch tc {
			case "wrong chat":
				g.Messages.Target = "oc_different_group"
			case "wrong scenario":
				g.Messages.Scenario = "assistant_message"
			case "changed identity":
				_ = st.PutSetting(context.Background(), outboundIdentityKey, "user")
			case "handback":
				body = `{"kind":"reply","text":"Please decide.","handback":true}`
			case "document changes":
				// A document/mutating suggestion is not an automatic plain-text chat reply.
				it.Source = "documents"
			case "repository send":
				g = standingRegistryGrant()
				g.Actions, g.Conditions = []string{"send"}, []string{}
			}
			if tc != "default" {
				_ = st.PutSetting(context.Background(), standingAuthorizationsKey, StandingAuthorizations{Revision: 1, Authorizations: []StandingAuthorization{g}})
			}
			if _, err := suggestTool(t, h, body); err != nil {
				t.Fatal(err)
			}
			if len(c.got) != 0 || currentSuggestion(it) == nil {
				t.Fatalf("%s bypassed confirmation", tc)
			}
		})
	}
}

func TestOutboundHandedOffSuggestionStaysManual(t *testing.T) {
	h, st, c, it := outboundTestHub(t)
	putMessageGrant(t, st, "inbox_reply")
	setSettings(t, h.Service, func(v *Settings) { v.Main = "m1" })
	h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusWorking},
		proto.Session{SessionID: "m1", Assistant: true})
	handOff(t, h, it)
	text := "A handed-off reply still needs the owner."
	if _, err := mainSuggest(h, "m1", string(standingJSON(t, map[string]string{
		"item": it.ID, "kind": "reply", "text": text,
	}))); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.mu.Lock()
	g := currentSuggestion(it)
	waiting := g != nil && g.Conversation != nil && g.Conversation.SessionID == "m1"
	version := it.SuggestSeq
	h.Service.inbox.mu.Unlock()
	if !waiting || len(c.got) != 0 || len(st.audit) != 0 {
		t.Fatalf("handed-off reply bypassed confirmation: waiting=%v sends=%+v audit=%+v", waiting, c.got, st.audit)
	}
	body := fmt.Sprintf(`{"version":%d,"action":"confirm"}`, version)
	if code, out := suggestionCall(t, h, it.ID, body); code != 200 {
		t.Fatalf("manual confirmation: %d %v", code, out)
	}
	if len(c.got) != 1 || c.got[0].Text != text || c.identities[0] != "bot" {
		t.Fatalf("manual handed-off reply no longer sends: %+v %v", c.got, c.identities)
	}
}

func TestOutboundAutomaticSendFailsClosedWithoutAudit(t *testing.T) {
	h, st, c, it := outboundTestHub(t)
	putMessageGrant(t, st, "inbox_reply")
	st.failAudit = true
	_, err := suggestTool(t, h, `{"kind":"reply","text":"Do not send without a ledger."}`)
	var failure *rpc.Error
	if !errors.As(err, &failure) || failure.Code != assistantwire.CodeInboxSendUnrecorded {
		t.Fatalf("audit failure was hidden: %v", err)
	}
	if len(c.got) != 0 {
		t.Fatal("send escaped without durable audit")
	}
	h.Service.inbox.mu.Lock()
	defer h.Service.inbox.mu.Unlock()
	a := suggestionAttempt(it, it.SuggestSeq)
	if a == nil || a.Status != suggestionFailed || a.Code != assistantwire.CodeInboxSendUnrecorded {
		t.Fatalf("audit failure should be recorded as unsent: %+v", a)
	}
}

func TestOutboundAssistantToolUsesGrantAndSendOnce(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	args := json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Assistant update.","idempotency_key":"example-update-1"}`)
	for attempt := 0; attempt < 2; attempt++ {
		_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", args)
		if (err != nil) != (attempt > 0) {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
	}
	if len(c.got) != 1 || len(c.identities) != 1 || c.identities[0] != "bot" {
		t.Fatalf("send-once/identity: %+v %v", c.got, c.identities)
	}
}

func TestOutboundToolRejectsTextOverUTF8ByteLimit(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	args := map[string]string{
		"channel": "larkcli", "target": "oc_example_group", "text": strings.Repeat("界", 5334), "idempotency_key": "oversize",
	}
	_, err := h.Service.toolMessageSend(t.Context(), "server", "s1", standingJSON(t, args))
	if err == nil || !strings.Contains(err.Error(), "16000 bytes") || len(c.got) != 0 || len(st.audit) != 0 {
		t.Fatalf("oversize text must fail before audit or transport: %v", err)
	}
}

func TestOutboundToolRejectsRestrictedSpaceEvenWithGrant(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	setSettings(t, h.Service, func(v *Settings) { v.MachineID = "server" })
	h.f.setSessions("server", proto.Session{SessionID: "health1", MachineID: "server", Assistant: true, Space: SpaceHealth})
	putMessageGrant(t, st, "assistant_message")
	args := json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Synthetic update.","idempotency_key":"restricted-space"}`)
	_, err := h.Service.runTool(t.Context(), "server", "health1", "message_send", args)
	if err == nil || !strings.Contains(err.Error(), "this conversation cannot send outward messages") || len(c.got) != 0 || len(st.audit) != 0 {
		t.Fatalf("restricted space must fail before audit or transport: %v", err)
	}
}

func TestOutboundManualInboxSenderMismatchPreventsTransport(t *testing.T) {
	h, _, c, it := outboundTestHub(t)
	path := "/api/v1/inbox/" + it.ID + "/reply"
	w := serve(h.Service, "POST", path, `{"text":"Synthetic manual reply","expected_sender_identity":"user"}`)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "outbound_sender_changed") || len(c.got) != 0 {
		t.Fatalf("mismatched sender must fail before transport: %d %s", w.Code, w.Body)
	}
	w = serve(h.Service, "POST", path, `{"text":"Synthetic manual reply","expected_sender_identity":"bot"}`)
	if w.Code != 200 || len(c.got) != 1 || c.identities[0] != "bot" {
		t.Fatalf("matching sender must be passed to transport: %d %s", w.Code, w.Body)
	}
}

func TestOutboundAuditCapsTextWithoutTruncatingTransport(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
	}{
		{"short", "An example update.\nAnother line."},
		{"boundary", strings.Repeat("x", 4000)},
		{"long_ascii", strings.Repeat("x", 16000)},
		{"multibyte", strings.Repeat("\u754c", 4001)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, st, c, _ := outboundTestHub(t)
			putMessageGrant(t, st, "assistant_message")
			payload := map[string]string{
				"channel": "larkcli", "target": "oc_example_group", "text": tc.text, "idempotency_key": "long-audit",
			}
			if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload)); err != nil {
				t.Fatal(err)
			}
			if len(c.got) != 1 || c.got[0].Text != tc.text {
				t.Fatal("audit truncation changed the transport's full text")
			}
			if len(st.audit) != 1 {
				t.Fatalf("audit rows = %d, want 1", len(st.audit))
			}
			row := st.audit[0]
			runes := []rune(tc.text)
			if !utf8.ValidString(row.Text) || row.Text != string(runes[:min(len(runes), 4000)]) {
				t.Errorf("audit text has %d characters, want the first %d", utf8.RuneCountInString(row.Text), min(len(runes), 4000))
			}
			summary := []rune(oneLine(tc.text))
			if row.Summary != string(summary[:min(len(summary), 300)]) {
				t.Errorf("audit summary has %d characters, want a bounded single-line summary", utf8.RuneCountInString(row.Summary))
			}
		})
	}
}

func TestOutboundInboxDuplicateSettlesSentAndFollowUp(t *testing.T) {
	h, st, c, it := outboundTestHub(t)
	ctx := context.Background()
	text := "The example reply was already delivered."
	reply := connector.InboxReply{Thread: it.Connector.Thread, ItemID: it.ID, Last: it.Last, Text: text}
	sendID := "auto-reply:" + namedClientID(it.Source+"\n"+reply.Thread+"\n"+reply.Last+"\nbot")
	// The extension kept the delivered ID, but the assistant lost its audit
	// claim and Inbox bookkeeping before receiving the transport's answer.
	if _, err := h.in.sendOnce(sendID, func() error {
		return c.Reply(connectorwire.WithSendIdentity(ctx, "bot"), reply)
	}); err != nil {
		t.Fatal(err)
	}
	putMessageGrant(t, st, "inbox_reply")
	if _, err := suggestTool(t, h, string(standingJSON(t, map[string]string{"kind": "reply", "text": text}))); err != nil {
		t.Fatalf("delivered duplicate failed confirmation: %v", err)
	}
	if len(c.got) != 1 || len(c.identities) != 1 || c.identities[0] != "bot" {
		t.Fatalf("duplicate resent or changed identity: sends=%d identities=%v", len(c.got), c.identities)
	}
	if len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), `"outcome":"already_delivered"`) {
		t.Fatalf("duplicate lost its audit outcome: %+v", st.audit)
	}
	h.Service.inbox.mu.Lock()
	if it.Handling.State != HandlingWaiting || it.Agent.SentOf != it.Last || it.Follow == nil ||
		it.Follow.CheckAt.IsZero() || currentSuggestion(it) != nil {
		t.Errorf("delivered duplicate lost sent/waiting state: handling=%+v agent=%+v follow=%+v", it.Handling, it.Agent, it.Follow)
	}
	kinds := chainKinds(it)
	if len(kinds) < 2 || kinds[len(kinds)-2] != ChainSent || kinds[len(kinds)-1] != ChainWaiting {
		t.Errorf("delivered duplicate lost sent/waiting chain: %v", kinds)
	}
	h.Service.inbox.mu.Unlock()
	st.imu.Lock()
	raw := append([]byte(nil), st.rows[it.ID]...)
	st.imu.Unlock()
	var saved InboxItem
	if err := json.Unmarshal(raw, &saved); err != nil || saved.Handling == nil ||
		saved.Handling.State != HandlingWaiting || saved.Agent == nil || saved.Agent.SentOf != it.Last || saved.Follow == nil {
		t.Errorf("delivered duplicate did not persist sent/waiting state: %s / %v", raw, err)
	}
	toldConv(t, h, text)
}

func TestOutboundFailureNeverRetriesOrChangesIdentity(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	c.fail = errors.New("the bot is not in this chat")
	args := json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Do not retry automatically.","idempotency_key":"failed-one"}`)
	for attempt := 0; attempt < 2; attempt++ {
		_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", args)
		if err == nil {
			t.Fatal("failed send reported success")
		}
	}
	if len(c.identities) != 1 || c.identities[0] != "bot" {
		t.Fatalf("retried or changed sender: %v", c.identities)
	}
	if len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), "outcome_unknown") {
		t.Fatalf("failed attempt missing: %+v", st.audit)
	}
}

func TestOutboundInboxRewordingCannotRetryAnUncertainSend(t *testing.T) {
	h, st, c, it := outboundTestHub(t)
	putMessageGrant(t, st, "inbox_reply")
	c.fail = errors.New("delivery outcome unknown")
	for _, text := range []string{"First wording.", "A reworded retry."} {
		h.Service.inbox.mu.Lock()
		it.Agent.State = AgentRunning
		h.Service.inbox.mu.Unlock()
		body, _ := json.Marshal(map[string]string{"kind": "reply", "text": text})
		if _, err := suggestTool(t, h, string(body)); err == nil {
			t.Fatal("uncertain/repeated source-message reply reported success")
		}
	}
	if len(c.identities) != 1 || len(st.audit) != 1 {
		t.Fatalf("rewording caused another attempt: identities=%v audit=%+v", c.identities, st.audit)
	}
}

func TestOutboundPendingAuditNeverTriggersAnotherSend(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	st.failOutcome = true
	args := json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Possibly delivered.","idempotency_key":"pending-one"}`)
	for range 2 {
		if _, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", args); err == nil {
			t.Fatal("pending outcome reported as confirmed delivery")
		}
	}
	if len(c.got) != 1 || len(st.audit) != 1 || !strings.Contains(string(st.audit[0].LetThrough), `"outcome":"pending"`) {
		t.Fatalf("pending audit retried or lost: %+v %+v", c.got, st.audit)
	}
}

func TestOutboundTransportDuplicateIsNotANewDelivery(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	payload := map[string]string{
		"channel": "larkcli", "target": "oc_example_group", "text": "The original message.", "idempotency_key": "surviving-send",
	}
	if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload)); err != nil {
		t.Fatal(err)
	}
	// Reconstruct the assistant without its audit claim; the manager still has
	// the delivered send ID, which must not certify a different attempted text.
	st = &outboundMemoryStore{inboxMemStore: st.inboxMemStore}
	h.Service.setStore(func() Store { return st })
	payload["text"] = "This different text was never sent."
	_, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload))
	var message *i18n.Message
	if !errors.As(err, &message) || message.Key != "assistant-outbound.already_delivered" {
		t.Fatalf("duplicate reported as a fresh successful send: %v", err)
	}
	if len(c.got) != 1 || c.got[0].Text != "The original message." || len(st.audit) != 1 ||
		st.audit[0].Text != payload["text"] || !strings.Contains(string(st.audit[0].LetThrough), `"outcome":"already_delivered"`) {
		t.Fatalf("duplicate lost its actual outcome: sends=%+v audit=%+v", c.got, st.audit)
	}
	if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload)); err == nil ||
		len(c.got) != 1 || len(st.audit) != 1 {
		t.Fatalf("duplicate attempt was not settled durably: sends=%+v audit=%+v err=%v", c.got, st.audit, err)
	}
}

func TestOutboundOldTransportIsRejectedBeforeSending(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	h.f.inbox = nil
	h.f.answerApp(AppInbox, assistantwire.InboxMessagePolicy, func(json.RawMessage) (any, error) {
		return map[string]bool{}, nil
	})
	sends := 0
	h.f.answerApp(AppInbox, assistantwire.InboxReply, func(json.RawMessage) (any, error) { sends++; return assistantwire.InboxSent{}, nil })
	_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send",
		json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Must not escape to an old transport.","idempotency_key":"old-one"}`))
	if err == nil || sends != 0 || len(st.audit) != 0 {
		t.Fatalf("old transport was used: sends=%d err=%v", sends, err)
	}
}

func TestOutboundSettingsRequireAFullOwnerDevice(t *testing.T) {
	h, _, _, _ := outboundTestHub(t)
	for _, role := range []string{"answer", "extension"} {
		for _, method := range []string{"GET", "POST"} {
			request := httptest.NewRequest(method, "/api/v1/assistant/outbound-messages", nil)
			request.Header.Set(RoleHeader, role)
			response := httptest.NewRecorder()
			h.Service.ServeHTTP(response, request)
			if response.Code != 403 {
				t.Fatalf("%s %s: %d %s", role, method, response.Code, response.Body)
			}
		}
	}
}

func TestOutboundTransportRechecksTheActualScope(t *testing.T) {
	for _, change := range []string{"recipient", "identity", "revocation", "invalid recipient"} {
		t.Run(change, func(t *testing.T) {
			h, st, c, _ := outboundTestHub(t)
			g := messageTestGrant("inbox_reply")
			target := "oc_example_group"
			switch change {
			case "recipient":
				target = "oc_different_group"
			case "identity":
				_ = st.PutSetting(context.Background(), outboundIdentityKey, "user")
			case "invalid recipient":
				g.Messages.Target, target = "", "unexpected"
			}
			list := StandingAuthorizations{Revision: 1, Authorizations: []StandingAuthorization{g}}
			if change == "revocation" {
				list.Authorizations = nil
			}
			_ = st.PutSetting(context.Background(), standingAuthorizationsKey, list)
			ctx := context.WithValue(context.Background(), outboundApprovalKey{}, outboundApproval{
				ID: g.ID, Kind: "standing_authorization", Scenario: "inbox_reply", Identity: "bot",
			})
			_, err := h.Service.connectorReply(ctx, "larkcli", connectorMessage(target, "Do not send outside the checked scope."), "scope-race")
			if err == nil || len(c.identities) != 0 || len(st.audit) != 0 {
				t.Fatalf("changed %s escaped the final scope check: sends=%v audit=%+v err=%v", change, c.identities, st.audit, err)
			}
		})
	}
}

func TestOutboundStandingSettingKeepsScopeAndProposalGuard(t *testing.T) {
	h, st, _, _ := outboundTestHub(t)
	ctx := context.Background()
	grant := messageTestGrant("inbox_reply")
	grant.ID = ""
	change, err := h.Service.setStandingAuthorizations(ctx, standingJSON(t, StandingAuthorizations{
		Authorizations: []StandingAuthorization{grant},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !change.applyChecksProposal {
		t.Fatal("standing settings must keep the original approved revision")
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		if !strings.HasPrefix(change.card(lang), messageScopeText(lang, *grant.Messages)+"\n\n") {
			t.Fatalf("%s card lost its explicit message scope: %s", lang, change.card(lang))
		}
	}
	if err := st.PutSetting(ctx, standingAuthorizationsKey, StandingAuthorizations{
		Revision: 1, Authorizations: []StandingAuthorization{},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := change.apply(ctx); !errors.Is(err, errStandingConflict) {
		t.Fatalf("stale scope approval: %v", err)
	}
	list, err := h.Service.standingAuthorizations(ctx)
	if err != nil || list.Revision != 1 || len(list.Authorizations) != 0 {
		t.Fatalf("stale approval changed authorizations: %+v, %v", list, err)
	}
}

func TestOutboundManualMessageNeedsItsOwnPermission(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	c.beforeReply = func() {
		if h.Service.standingMu.TryLock() {
			h.Service.standingMu.Unlock()
			t.Error("manual send allowed an identity change during transport")
		}
	}
	_ = st.PutSetting(context.Background(), outboundIdentityKey, "user")
	done := make(chan error, 1)
	go func() {
		_, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Owner-approved example.","idempotency_key":"manual-one"}`))
		done <- err
	}()
	card, ok := awaitCard(h.Service)
	if !ok || card.ToolName != "message_send" || !strings.Contains(card.Summary, "oc_example_group") || !strings.Contains(card.Summary, "Owner-approved example.") {
		t.Fatalf("missing precise manual card: %+v", card)
	}
	if len(c.got) != 0 {
		t.Fatal("sent before owner approval")
	}
	yes := true
	_, err := h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &yes})})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("manual send did not finish")
	}
	if len(c.got) != 1 || c.identities[0] != "user" || c.got[0].Thread != "larkcli:chat:oc_example_group" ||
		c.got[0].Text != "Owner-approved example." {
		t.Fatalf("selected sender ignored: %+v %v", c.got, c.identities)
	}
	if len(st.audit) != 1 || st.audit[0].MessageRef != "om_example_sent_1" ||
		!strings.Contains(string(st.audit[0].Target), `"identity":"user"`) {
		t.Fatalf("manual approval card did not persist message_ref and identity: %+v", st.audit)
	}
}

func TestOutboundPendingCardRejectsChangedIdentity(t *testing.T) {
	for _, before := range []string{"bot", "user"} {
		t.Run(before, func(t *testing.T) {
			h, st, c, _ := outboundTestHub(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := st.PutSetting(ctx, outboundIdentityKey, before); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := h.Service.toolMessageSend(ctx, "server", "s1", json.RawMessage(
					`{"channel":"larkcli","target":"oc_example_group","text":"Only this approved sender.","idempotency_key":"pending-sender"}`))
				done <- err
			}()
			card, ok := awaitCard(h.Service)
			if !ok || !strings.Contains(card.Summary, "Only this approved sender.") ||
				!strings.Contains(card.Summary, "oc_example_group") {
				t.Fatalf("missing bound approval card: %+v", card)
			}
			after := "user"
			if before == after {
				after = "bot"
			}
			change, err := h.Service.setOutboundIdentity(ctx, standingJSON(t, after))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := change.apply(ctx); err != nil {
				t.Fatal(err)
			}
			yes := true
			if _, err := h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID,
				Answer: standingJSON(t, proto.Resolution{Allow: &yes})}); !errors.Is(err, errNotPending) {
				t.Fatalf("stale sender answer err = %v, want errNotPending", err)
			}
			select {
			case err := <-done:
				var message *i18n.Message
				if !errors.As(err, &message) || message.Key != "assistant-outbound.scope_changed" {
					t.Fatalf("stale sender approval was not refused: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("stale approval did not settle")
			}
			if len(c.identities) != 0 || len(st.audit) != 0 {
				t.Fatalf("stale approval reached transport: senders=%v audit=%+v", c.identities, st.audit)
			}
		})
	}
}

func TestOutboundQueuedMessageReadsTheNewDefaultAfterIdentityChange(t *testing.T) {
	h, st, c, _ := outboundTestHub(t)
	putMessageGrant(t, st, "assistant_message")
	st.identityRead = make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.Service.standingMu.Lock()
	started, done := make(chan struct{}), make(chan error, 1)
	go func() {
		close(started)
		_, err := h.Service.runTool(ctx, "server", "s1", "message_send",
			json.RawMessage(`{"channel":"larkcli","target":"oc_example_group","text":"Read the new sender.","idempotency_key":"identity-race"}`))
		done <- err
	}()
	<-started
	readBeforeChange := false
	select {
	case <-st.identityRead:
		readBeforeChange = true
	case <-time.After(100 * time.Millisecond):
	}
	_ = st.PutSetting(context.Background(), outboundIdentityKey, "user")
	h.Service.standingMu.Unlock()
	if readBeforeChange {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
		t.Fatal("queued automatic send read the old identity outside the grant/change lock")
	}
	card, ok := awaitCard(h.Service)
	if !ok || len(c.got) != 0 {
		t.Fatal("old bot grant covered the newly selected user identity")
	}
	no := false
	if _, err := h.Service.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID,
		Answer: standingJSON(t, proto.Resolution{Allow: &no})}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("declined message reported sent")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("declined identity card did not settle")
	}
}

func TestOutboundRegistryAndLedgerPersistInDatabase(t *testing.T) {
	ctx := context.Background()
	database := taskRecoveryDatabase(t)
	f := newFakeHub().withMachine()
	f.answerApp(AppInbox, assistantwire.InboxConfigMethod, func(json.RawMessage) (any, error) { return assistantwire.InboxConfig{}, nil })
	f.answerApp(AppInbox, assistantwire.InboxOutboundPrepare, func(json.RawMessage) (any, error) { return assistantwire.InboxOutboundPrepareResult{}, nil })
	f.answerApp(AppInbox, assistantwire.InboxMessagePolicy, func(json.RawMessage) (any, error) { return map[string]bool{"sender_identity": true}, nil })
	sends := 0
	f.answerApp(AppInbox, assistantwire.InboxReply, func(raw json.RawMessage) (any, error) {
		if !strings.Contains(string(raw), `"sender_identity":"bot"`) {
			t.Errorf("sender override missing: %s", raw)
		}
		sends++
		return assistantwire.InboxSent{MessageRef: "om_example_durable"}, nil
	})
	s := newServiceOn(t, f, database)
	putMessageGrant(t, s.store(), "assistant_message")
	text := "A durable synthetic example."
	payload := standingJSON(t, map[string]string{
		"channel": "larkcli", "target": "oc_example_group", "text": text, "idempotency_key": "durable-one",
	})
	if _, err := s.toolMessageSend(ctx, "server", "s1", payload); err != nil {
		t.Fatal(err)
	}
	rows, _, err := database.SentAsUsers(ctx, 0, 10, "larkcli")
	if err != nil || sends != 1 || len(rows) != 1 || rows[0].Text != text || rows[0].MessageRef != "om_example_durable" ||
		rows[0].OriginKind != connectorwire.SentOriginAPI || rows[0].NodeID != "server" || rows[0].Lang != proto.VoiceLintLangEn ||
		rows[0].PipelineVersion != "" || rows[0].LintHits != nil || rows[0].EditReason != "" ||
		!strings.Contains(string(rows[0].LetThrough), "sa_messages") ||
		!strings.Contains(string(rows[0].LetThrough), `"outcome": "sent"`) {
		t.Fatalf("durable ledger: %+v sends=%d err=%v", rows, sends, err)
	}
	restarted := newServiceOn(t, f, database)
	if _, err := restarted.toolMessageSend(ctx, "server", "s1", payload); err == nil || sends != 1 {
		t.Fatalf("reconstruction resent a delivered intent: sends=%d err=%v", sends, err)
	}
	if g, err := restarted.messageGrant(ctx, "larkcli", "oc_example_group", "assistant_message", "bot"); err != nil || g == nil {
		t.Fatalf("restart lost grant: %+v %v", g, err)
	}
	if response := serve(restarted, "DELETE", "/api/v1/assistant/standing-authorizations/sa_messages", ""); response.Code != 200 {
		t.Fatal(response.Body)
	}
	if g, err := s.messageGrant(ctx, "larkcli", "oc_example_group", "assistant_message", "bot"); err != nil || g != nil {
		t.Fatalf("revoked grant cached: %+v %v", g, err)
	}
}

func TestOutboundCapturesMessageRefOnlyOnConfirmedDelivery(t *testing.T) {
	t.Run("assistant_message records message_ref", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		c.nextRef = "om_example_tool_msg"
		putMessageGrant(t, st, "assistant_message")
		payload := standingJSON(t, map[string]string{
			"channel": "larkcli", "target": "oc_example_group", "text": "Tool update.", "idempotency_key": "ref-tool-1",
		})
		if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", payload); err != nil {
			t.Fatal(err)
		}
		if len(st.audit) != 1 || st.audit[0].MessageRef != "om_example_tool_msg" {
			t.Fatalf("audit row = %+v, want MessageRef om_example_tool_msg", st.audit)
		}
	})

	t.Run("auto inbox reply records message_ref", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		h.Service.inbox.handing.Lock()
		t.Cleanup(h.Service.inbox.handing.Unlock)
		c.nextRef = "om_example_inbox_reply"
		putMessageGrant(t, st, "inbox_reply")
		if _, err := suggestTool(t, h, `{"kind":"reply","text":"Auto reply."}`); err != nil {
			t.Fatal(err)
		}
		if len(st.audit) != 1 || st.audit[0].MessageRef != "om_example_inbox_reply" ||
			st.audit[0].OriginKind != connectorwire.SentOriginInboxAgent || st.audit[0].PipelineVersion != "" {
			t.Fatalf("audit row = %+v, want inbox_agent bot row", st.audit)
		}
	})

	t.Run("failed send leaves message_ref empty", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		c.nextRef = "om_should_not_persist"
		c.fail = errors.New("send refused")
		putMessageGrant(t, st, "assistant_message")
		payload := standingJSON(t, map[string]string{
			"channel": "larkcli", "target": "oc_example_group", "text": "Will fail.", "idempotency_key": "ref-fail-1",
		})
		if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", payload); err == nil {
			t.Fatal("expected send failure")
		}
		if len(st.audit) != 1 || st.audit[0].MessageRef != "" {
			t.Fatalf("failed send persisted ref: %+v", st.audit)
		}
	})

	t.Run("already_delivered duplicate leaves message_ref empty", func(t *testing.T) {
		h, st, c, _ := outboundTestHub(t)
		c.nextRef = "om_first_send"
		putMessageGrant(t, st, "assistant_message")
		payload := map[string]string{
			"channel": "larkcli", "target": "oc_example_group", "text": "Original.", "idempotency_key": "ref-dup-1",
		}
		if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload)); err != nil {
			t.Fatal(err)
		}
		if len(st.audit) != 1 || st.audit[0].MessageRef != "om_first_send" {
			t.Fatalf("first audit row = %+v", st.audit)
		}
		st2 := &outboundMemoryStore{inboxMemStore: st.inboxMemStore}
		h.Service.setStore(func() Store { return st2 })
		if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, payload)); err == nil {
			t.Fatal("expected already_delivered error")
		}
		if len(st2.audit) != 1 || st2.audit[0].MessageRef != "" || !strings.Contains(string(st2.audit[0].LetThrough), `"outcome":"already_delivered"`) {
			t.Fatalf("duplicate audit row = %+v", st2.audit)
		}
	})
}

type outboundRuleStore struct {
	*outboundMemoryStore
	evMu   sync.Mutex
	events []db.WorkEvent
}

func (st *outboundRuleStore) PutSessionWork(context.Context, db.SessionWork) error { return nil }
func (st *outboundRuleStore) SessionWorks(context.Context, time.Time) ([]db.SessionWork, error) {
	return nil, nil
}
func (st *outboundRuleStore) PruneSessionWork(context.Context, time.Time) error { return nil }
func (st *outboundRuleStore) AddWorkEvent(_ context.Context, e db.WorkEvent) error {
	st.evMu.Lock()
	st.events = append(st.events, e)
	st.evMu.Unlock()
	return nil
}
func (st *outboundRuleStore) WorkEvents(_ context.Context, since time.Time) ([]db.WorkEvent, error) {
	st.evMu.Lock()
	defer st.evMu.Unlock()
	var out []db.WorkEvent
	for _, e := range st.events {
		if !e.At.Before(since) {
			out = append(out, e)
		}
	}
	return out, nil
}
func (st *outboundRuleStore) WorkEventsBetween(_ context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error) {
	st.evMu.Lock()
	defer st.evMu.Unlock()
	var out []db.WorkEvent
	for _, e := range st.events {
		if !e.At.Before(since) && !e.At.After(until) {
			for _, k := range kinds {
				if e.Kind == k {
					out = append(out, e)
					break
				}
			}
		}
	}
	return out, nil
}
func (st *outboundRuleStore) TodoDecisionsSince(context.Context, time.Time) ([]db.TodoDecisionRow, error) {
	return nil, nil
}
func (st *outboundRuleStore) TaskPlansMadeSince(context.Context, time.Time) ([]db.TaskPlanRow, error) {
	return nil, nil
}

func TestOutboundMessageSendLearnsBotStandingRuleAndBlocksUserIdentity(t *testing.T) {
	t.Run("three bot approvals attach suggestion and Always automates future sends", func(t *testing.T) {
		h, baseStore, transport, _ := outboundTestHub(t)
		st := &outboundRuleStore{outboundMemoryStore: baseStore}
		h.Service.setStore(func() Store { return st })
		const target = "oc_example_eng_group"
		ctx := context.Background()

		// Only the fourth manual approval should offer a standing rule.
		for i := 1; i <= 4; i++ {
			text := "Routine status update."
			if i == 4 {
				text = "Fourth update."
			}
			raw := standingJSON(t, map[string]string{
				"channel": "larkcli", "target": target, "text": text, "idempotency_key": fmt.Sprintf("bot-learn-%d", i),
			})
			card, done := startMessageSendCard(t, h.Service, "server", "s1", string(raw))
			if card.ToolName != "message_send" {
				t.Fatalf("missing message_send card for %d", i)
			}
			if i < 4 && card.Suggestion != nil {
				t.Fatalf("card %d carried premature suggestion: %+v", i, card.Suggestion)
			}
			if i == 4 {
				rule := card.Suggestion
				if rule == nil || rule.Kind != ruleKindStanding || rule.Scope.Directory != target || rule.Scope.Action != "send" {
					t.Fatalf("fourth card missing expected bot send suggestion: %+v", card)
				}
				if w := ruleRequest(h.Service, roleFull, "/api/v1/assistant/rule-suggestions/"+rule.ID+"/always"); w.Code != 200 {
					t.Fatalf("always failed: %d %s", w.Code, w.Body)
				}
			}
			if _, err := h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":true}`)}); err != nil {
				t.Fatal(err)
			}
			if r := <-done; r.err != nil {
				t.Fatalf("send %d failed: %v", i, r.err)
			}
		}

		// Fifth send succeeds automatically without popping a card.
		beforeSends := len(transport.got)
		if _, err := h.Service.toolMessageSend(ctx, "server", "s1", standingJSON(t, map[string]string{
			"channel": "larkcli", "target": target, "text": "Fifth automatic update.", "idempotency_key": "bot-learn-5",
		})); err != nil {
			t.Fatalf("fifth send should succeed automatically via learned rule: %v", err)
		}
		if len(transport.got) != beforeSends+1 {
			t.Fatalf("sends = %d, want %d", len(transport.got), beforeSends+1)
		}
	})

	t.Run("user identity sends never record or suggest a standing rule", func(t *testing.T) {
		h, baseStore, _, _ := outboundTestHub(t)
		st := &outboundRuleStore{outboundMemoryStore: baseStore}
		h.Service.setStore(func() Store { return st })
		if err := st.PutSetting(context.Background(), outboundIdentityKey, "user"); err != nil {
			t.Fatal(err)
		}
		const target = "oc_example_user_group"
		ctx := context.Background()

		for i := 1; i <= 4; i++ {
			raw := standingJSON(t, map[string]string{
				"channel": "larkcli", "target": target, "text": "Personal identity message.", "idempotency_key": fmt.Sprintf("user-send-%d", i),
			})
			card, done := startMessageSendCard(t, h.Service, "server", "s1", string(raw))
			if card.ToolName != "message_send" {
				t.Fatalf("missing card on user send %d", i)
			}
			if card.Suggestion != nil {
				t.Fatalf("user-identity send %d must NEVER carry a rule suggestion: %+v", i, card.Suggestion)
			}
			if _, err := h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":true}`)}); err != nil {
				t.Fatal(err)
			}
			if r := <-done; r.err != nil {
				t.Fatalf("user send %d failed: %v", i, r.err)
			}
		}
		st.evMu.Lock()
		msgRuleEvents := 0
		for _, ev := range st.events {
			if ev.Kind == ruleMessageSendEvent {
				msgRuleEvents++
			}
		}
		st.evMu.Unlock()
		if msgRuleEvents != 0 {
			t.Fatalf("user-identity sends recorded %d %s events, want 0", msgRuleEvents, ruleMessageSendEvent)
		}
		if cands, err := h.Service.ruleCandidates(ctx, true); err != nil || len(cands) != 0 {
			t.Fatalf("user-identity sends earned rule candidates: %+v err=%v", cands, err)
		}
	})

	t.Run("explicit owner decline resets consecutive bot approval streak", func(t *testing.T) {
		h, baseStore, _, _ := outboundTestHub(t)
		st := &outboundRuleStore{outboundMemoryStore: baseStore}
		h.Service.setStore(func() Store { return st })
		const target = "oc_example_reset_group"
		ctx := context.Background()

		sendDecision := func(key string, allow bool) proto.Interaction {
			t.Helper()
			done := make(chan error, 1)
			go func() {
				_, err := h.Service.toolMessageSend(ctx, "server", "s1", standingJSON(t, map[string]string{
					"channel": "larkcli", "target": target, "text": "Routine check.", "idempotency_key": key,
				}))
				done <- err
			}()
			card, ok := awaitCard(h.Service)
			if !ok || card.ToolName != "message_send" {
				t.Fatalf("missing card for %s", key)
			}
			if _, err := h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); err != nil {
				t.Fatal(err)
			}
			err := <-done
			if allow && err != nil {
				t.Fatalf("allowed send %s failed: %v", key, err)
			}
			if !allow && err == nil {
				t.Fatalf("declined send %s succeeded", key)
			}
			return card
		}

		sendDecision("reset-1", true)
		sendDecision("reset-2", true)
		sendDecision("reset-3-decline", false)
		sendDecision("reset-4", true)
		if card := sendDecision("reset-5", true); card.Suggestion != nil {
			t.Fatalf("decline did not reset streak before 5th card: %+v", card.Suggestion)
		}
		if card := sendDecision("reset-6", true); card.Suggestion != nil {
			t.Fatalf("streak should only reach 3 after 6th approval, got premature suggestion: %+v", card.Suggestion)
		}
		// Now 3 consecutive approvals (reset-4, reset-5, reset-6) have occurred -> 7th card gets suggestion.
		if card := sendDecision("reset-7", true); card.Suggestion == nil || card.Suggestion.Scope.Directory != target {
			t.Fatalf("7th card after 3 post-decline approvals missing suggestion: %+v", card.Suggestion)
		}
	})

	t.Run("edited sends never increment 3x auto-send streak", func(t *testing.T) {
		h, baseStore, _, _ := outboundTestHub(t)
		st := &outboundRuleStore{outboundMemoryStore: baseStore}
		h.Service.setStore(func() Store { return st })
		const target = "oc_example_edited_group"
		ctx := context.Background()

		for i := 1; i <= 4; i++ {
			done := make(chan error, 1)
			go func(idx int) {
				_, err := h.Service.toolMessageSend(ctx, "server", "s1", standingJSON(t, map[string]string{
					"channel": "larkcli", "target": target, "text": "Original draft text.", "idempotency_key": fmt.Sprintf("edited-%d", idx),
				}))
				done <- err
			}(i)
			card, ok := awaitCard(h.Service)
			if !ok || card.ToolName != "message_send" {
				t.Fatalf("missing card on edited send %d", i)
			}
			if card.Suggestion != nil {
				t.Fatalf("edited sends must never trigger a rule suggestion on card %d: %+v", i, card.Suggestion)
			}
			allow := true
			if _, err := h.Service.Action(ctx, Action{
				Op: "answer", InteractionID: card.ID,
				Answer: standingJSON(t, proto.Resolution{Allow: &allow, EditedText: fmt.Sprintf("Owner edited text %d.", i)}),
			}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("edited send %d failed: %v", i, err)
			}
		}
		st.evMu.Lock()
		msgRuleEvents := 0
		for _, ev := range st.events {
			if ev.Kind == ruleMessageSendEvent {
				msgRuleEvents++
			}
		}
		st.evMu.Unlock()
		if msgRuleEvents != 0 {
			t.Fatalf("edited sends recorded %d %s events, want 0", msgRuleEvents, ruleMessageSendEvent)
		}
		if cands, err := h.Service.ruleCandidates(ctx, true); err != nil || len(cands) != 0 {
			t.Fatalf("edited sends earned rule candidates: %+v err=%v", cands, err)
		}
	})

	t.Run("non-group ChatScope DMs and unknown scopes never record or suggest group rules", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			scope       connector.OutboundChatScope
			wantSuggest bool
		}{
			{name: "bot_dm excluded", scope: connector.OutboundChatScopeBotDM, wantSuggest: false},
			{name: "owner_dm excluded", scope: connector.OutboundChatScopeOwnerDM, wantSuggest: false},
			{name: "unknown scope excluded", scope: connector.OutboundChatScopeUnknown, wantSuggest: false},
			{name: "group scope eligible", scope: connector.OutboundChatScopeGroup, wantSuggest: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, baseStore, _, _ := outboundTestHub(t)
				st := &outboundRuleStore{outboundMemoryStore: baseStore}
				h.Service.setStore(func() Store { return st })
				target := "oc_example_scope_" + string(tc.scope)
				botConn := &stubSenderConnector{
					id: "larkcli", name: "Lark via lark-cli",
					prepareFn: func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
						return connector.OutboundPrepareResult{
							Supported: true,
							Options: []connector.OutboundOption{{
								OptionKey:    "bot",
								Label:        "Bot (lark-cli)",
								Identity:     connector.OutboundIdentityBot,
								ChatScope:    tc.scope,
								ResolvedName: "Scoped Chat",
							}},
						}, nil
					},
					sendFn: func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error) {
						return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent, MessageRef: "om_scope_1"}, nil
					},
				}
				h.in.conns = []connector.Connector{botConn}
				ctx := context.Background()

				var fourthCard proto.Interaction
				for i := 1; i <= 4; i++ {
					done := make(chan error, 1)
					go func(idx int) {
						_, err := h.Service.toolMessageSend(ctx, "server", "s1", standingJSON(t, map[string]string{
							"channel": "larkcli", "target": target, "text": "Scoped status update.", "idempotency_key": fmt.Sprintf("scope-%s-%d", tc.scope, idx),
						}))
						done <- err
					}(i)
					card, ok := awaitCard(h.Service)
					if !ok || card.ToolName != "message_send" {
						t.Fatalf("missing card %d for scope %s", i, tc.scope)
					}
					if i == 4 {
						fourthCard = card
					}
					allow := true
					if _, err := h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); err != nil {
						t.Fatal(err)
					}
					if err := <-done; err != nil {
						t.Fatalf("send %d for scope %s failed: %v", i, tc.scope, err)
					}
				}
				if tc.wantSuggest {
					if fourthCard.Suggestion == nil || fourthCard.Suggestion.Scope.Directory != target {
						t.Fatalf("group scope should attach suggestion on 4th card, got %+v", fourthCard.Suggestion)
					}
				} else {
					if fourthCard.Suggestion != nil {
						t.Fatalf("non-group scope %s must never attach group suggestion: %+v", tc.scope, fourthCard.Suggestion)
					}
					if cands, err := h.Service.ruleCandidates(ctx, true); err != nil || len(cands) != 0 {
						t.Fatalf("non-group scope %s earned rule candidates: %+v err=%v", tc.scope, cands, err)
					}
				}
			})
		}
	})

	t.Run("declining a user-identity larkcli card resets pending bot streak for that chat", func(t *testing.T) {
		h, baseStore, _, _ := outboundTestHub(t)
		st := &outboundRuleStore{outboundMemoryStore: baseStore}
		h.Service.setStore(func() Store { return st })
		const target = "oc_example_user_decline_reset"
		ctx := context.Background()

		sendDecision := func(key string, allow bool) proto.Interaction {
			t.Helper()
			done := make(chan error, 1)
			go func() {
				_, err := h.Service.toolMessageSend(ctx, "server", "s1", standingJSON(t, map[string]string{
					"channel": "larkcli", "target": target, "text": "Routine check.", "idempotency_key": key,
				}))
				done <- err
			}()
			card, ok := awaitCard(h.Service)
			if !ok || card.ToolName != "message_send" {
				t.Fatalf("missing card for %s", key)
			}
			if _, err := h.Service.Action(ctx, Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); err != nil {
				t.Fatal(err)
			}
			err := <-done
			if allow && err != nil {
				t.Fatalf("allowed send %s failed: %v", key, err)
			}
			if !allow && err == nil {
				t.Fatalf("declined send %s succeeded", key)
			}
			return card
		}

		// Two bot approvals build streak to 2.
		sendDecision("udr-1", true)
		sendDecision("udr-2", true)
		// Owner switches to personal user identity and declines a send to the same chat.
		if err := st.PutSetting(ctx, outboundIdentityKey, "user"); err != nil {
			t.Fatal(err)
		}
		sendDecision("udr-3-user-decline", false)
		// Switch back to bot: streak must be reset to 0, so the next 2 bot approvals do NOT trigger suggestion.
		if err := st.PutSetting(ctx, outboundIdentityKey, "bot"); err != nil {
			t.Fatal(err)
		}
		if card := sendDecision("udr-4-bot", true); card.Suggestion != nil {
			t.Fatalf("user-identity decline failed to reset bot streak (4th card): %+v", card.Suggestion)
		}
		if card := sendDecision("udr-5-bot", true); card.Suggestion != nil {
			t.Fatalf("user-identity decline failed to reset bot streak (5th card): %+v", card.Suggestion)
		}
		if card := sendDecision("udr-6-bot", true); card.Suggestion != nil {
			t.Fatalf("streak should only reach 3 after 6th approval, got premature suggestion: %+v", card.Suggestion)
		}
		if card := sendDecision("udr-7-bot", true); card.Suggestion == nil || card.Suggestion.Scope.Directory != target {
			t.Fatalf("7th card after 3 post-decline bot approvals missing suggestion: %+v", card.Suggestion)
		}
	})
}

type stubReplySenderConnector struct {
	*stubSenderConnector
	chatMu        sync.Mutex
	chatCalls     int
	messageChatFn func(ctx context.Context, identity, messageID string) (string, bool, error)
}

func (c *stubReplySenderConnector) MessageChat(ctx context.Context, identity, messageID string) (string, bool, error) {
	c.chatMu.Lock()
	c.chatCalls++
	fn := c.messageChatFn
	c.chatMu.Unlock()
	if fn != nil {
		return fn(ctx, identity, messageID)
	}
	return "", false, nil
}

func (c *stubReplySenderConnector) messageChatCallCount() int {
	c.chatMu.Lock()
	defer c.chatMu.Unlock()
	return c.chatCalls
}

func newVerifiedBotReplyConnector(chatFn func(ctx context.Context, identity, messageID string) (string, bool, error)) *stubReplySenderConnector {
	return &stubReplySenderConnector{
		stubSenderConnector: &stubSenderConnector{
			id:   "larkcli",
			name: "Lark via lark-cli",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				if !validMessageChat(req.Target) {
					return connector.OutboundPrepareResult{Supported: false}, nil
				}
				scope := connector.OutboundChatScopeGroup
				if req.Target == "oc_example_owner_dm" {
					scope = connector.OutboundChatScopeOwnerDM
				} else if req.Target == "oc_example_bot_dm" {
					scope = connector.OutboundChatScopeBotDM
				}
				option := func(key, label string, identity connectorwire.OutboundIdentity) connector.OutboundOption {
					return connector.OutboundOption{OptionKey: key, Label: label, Identity: identity, ChatScope: scope,
						ResolvedTarget: req.Target, ResolvedName: "Example Group"}
				}
				return connector.OutboundPrepareResult{
					Supported: true, ReplyPreview: "Example Peer: Parent update",
					Options: []connector.OutboundOption{
						option("bot", "Bot (lark-cli)", connector.OutboundIdentityBot),
						option("user", "Me (lark-cli)", connector.OutboundIdentityUser),
					},
				}, nil
			},
			sendFn: func(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
				return connector.OutboundSendResult{
					Outcome:      connector.OutboundOutcomeSent,
					MessageRef:   "om_example_reply_sent",
					RecallAction: "message_send",
					Target:       map[string]string{"chat": req.Target, "identity": req.OptionKey},
				}, nil
			},
		},
		messageChatFn: chatFn,
	}
}

func TestOutboundStandingBotGroupReplyVerificationAndFailClosed(t *testing.T) {
	t.Run("authorized larkcli bot group with verified same-chat reply_to auto-sends quote and thread replies", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")

		var gotIdentities []string
		botConn := newVerifiedBotReplyConnector(func(_ context.Context, identity, messageID string) (string, bool, error) {
			gotIdentities = append(gotIdentities, identity)
			if messageID == "om_example_parent_1" || messageID == "om_example_parent_2" {
				return "oc_example_group", true, nil
			}
			return "", false, nil
		})
		extPlug := &stubSenderConnector{
			id: "extim", name: "External IM",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey: "acct:1", Label: "Me", Identity: connector.OutboundIdentityUser,
						ChatScope: connector.OutboundChatScopeGroup, ResolvedTarget: req.Target, ResolvedName: "Example Group",
					}},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{botConn, extPlug}

		for _, tc := range []struct {
			name          string
			replyTo       string
			replyInThread bool
			key           string
		}{
			{"quote reply", "om_example_parent_1", false, "stand-reply-quote-1"},
			{"thread reply", "om_example_parent_2", true, "stand-reply-thread-1"},
		} {
			out, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", standingJSON(t, map[string]any{
				"channel":         "larkcli",
				"target":          "oc_example_group",
				"text":            "Acknowledged.",
				"reply_to":        tc.replyTo,
				"reply_in_thread": tc.replyInThread,
				"idempotency_key": tc.key,
			}))
			if err != nil || out != `{"sent":true}` {
				t.Fatalf("%s: out=%q err=%v", tc.name, out, err)
			}
		}

		if extPlug.prepares() != 0 || len(extPlug.sentList()) != 0 {
			t.Fatalf("standing reply touched external plugin: prepares=%d sends=%d", extPlug.prepares(), len(extPlug.sentList()))
		}
		if len(gotIdentities) != 2 || gotIdentities[0] != "bot" || gotIdentities[1] != "bot" {
			t.Fatalf("message chat lookup identities = %v, want [bot bot]", gotIdentities)
		}
		sent := botConn.sentList()
		if len(sent) != 2 {
			t.Fatalf("bot sends = %d, want 2", len(sent))
		}
		if sent[0].OptionKey != "bot" || sent[0].Target != "oc_example_group" || sent[0].ReplyTo != "om_example_parent_1" || sent[0].ReplyInThread {
			t.Fatalf("quote send = %+v", sent[0])
		}
		if sent[1].OptionKey != "bot" || sent[1].Target != "oc_example_group" || sent[1].ReplyTo != "om_example_parent_2" || !sent[1].ReplyInThread {
			t.Fatalf("thread send = %+v", sent[1])
		}
		if len(st.audit) != 2 {
			t.Fatalf("audit rows = %d, want 2", len(st.audit))
		}
		var target0, target1 map[string]string
		_ = json.Unmarshal(st.audit[0].Target, &target0)
		_ = json.Unmarshal(st.audit[1].Target, &target1)
		if target0["reply_to"] != "om_example_parent_1" || target0["reply_in_thread"] != "" || target0["identity"] != "bot" {
			t.Fatalf("quote audit target = %+v", target0)
		}
		if target1["reply_to"] != "om_example_parent_2" || target1["reply_in_thread"] != "true" || target1["identity"] != "bot" {
			t.Fatalf("thread audit target = %+v", target1)
		}
		if !strings.Contains(string(st.audit[0].LetThrough), `"kind":"standing_authorization"`) ||
			!strings.Contains(string(st.audit[1].LetThrough), `"authorization_id":"sa_messages"`) {
			t.Fatalf("standing reply audit let_through = %s / %s", st.audit[0].LetThrough, st.audit[1].LetThrough)
		}

		// Duplicate idempotency_key is still stopped by send-once claim.
		if _, err := h.Service.runTool(context.Background(), "server", "s1", "message_send", standingJSON(t, map[string]any{
			"channel":         "larkcli",
			"target":          "oc_example_group",
			"text":            "Acknowledged.",
			"reply_to":        "om_example_parent_1",
			"idempotency_key": "stand-reply-quote-1",
		})); err == nil {
			t.Fatal("duplicate standing reply succeeded twice")
		}
		if len(botConn.sentList()) != 2 {
			t.Fatalf("duplicate standing reply resent: %d", len(botConn.sentList()))
		}
	})

	t.Run("unverified reply_to falls back to manual approval", func(t *testing.T) {
		prevTimeout := outboundReplyChatTimeout
		outboundReplyChatTimeout = 60 * time.Millisecond
		t.Cleanup(func() { outboundReplyChatTimeout = prevTimeout })

		for _, tc := range []struct {
			name, chat                        string
			quote, missing, timeout, noReader bool
			err                               error
		}{
			{name: "other unauthorized group quote", chat: "oc_example_other_group", quote: true},
			{name: "other unauthorized group thread", chat: "oc_example_other_group"},
			{name: "direct message oc_ chat", chat: "oc_example_owner_dm", quote: true},
			{name: "direct message ou_ target", chat: "ou_example_alice"},
			{name: "lookup returns API error", err: errors.New("lark-cli message lookup failed")},
			{name: "lookup times out", timeout: true},
			{name: "lookup returns not found", missing: true},
			{name: "lookup returns empty chat_id with found true"},
			{name: "lookup returns malformed non-oc chat_id", chat: "oc_example_group:thread:omt_1"},
			{name: "connector lacks MessageChatReader capability", noReader: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h, st, _, _ := outboundTestHub(t)
				putMessageGrant(t, st, "assistant_message")
				bot := newVerifiedBotReplyConnector(func(ctx context.Context, _, _ string) (string, bool, error) {
					if tc.timeout {
						<-ctx.Done()
						return "", false, ctx.Err()
					}
					return tc.chat, !tc.missing && tc.err == nil, tc.err
				})
				h.in.conns = []connector.Connector{bot}
				if tc.noReader {
					h.in.conns[0] = bot.stubSenderConnector
				}
				raw := standingJSON(t, map[string]any{
					"channel": "larkcli", "target": "oc_example_group", "text": "Must fail closed.",
					"reply_to": "om_example_parent_1", "reply_in_thread": !tc.quote, "idempotency_key": "fc-" + tc.name,
				})
				card, done := startMessageSendCard(t, h.Service, "server", "s1", string(raw))
				if card.ToolName != "message_send" || !strings.Contains(card.Summary, "om_example_parent_1") || card.Suggestion != nil {
					t.Fatalf("missing original reply or unexpected rule: %+v", card)
				}
				if len(bot.sentList()) != 0 || len(st.audit) != 0 {
					t.Fatalf("dispatched before decision: sends=%d audit=%d", len(bot.sentList()), len(st.audit))
				}
				if _, err := h.Service.Action(t.Context(), Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":false}`)}); err != nil {
					t.Fatal(err)
				}
				if res := <-done; res.err == nil || len(bot.sentList()) != 0 {
					t.Fatalf("declined send: %+v, sends=%d", res, len(bot.sentList()))
				}
			})
		}

		// Legacy connector without CapOutboundSend must never auto-send or drop reply_to.
		t.Run("legacy connector without CapOutboundSend fails closed and never drops reply_to", func(t *testing.T) {
			h, st, legacyConn, _ := outboundTestHub(t)
			putMessageGrant(t, st, "assistant_message")
			if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
				"channel":         "larkcli",
				"target":          "oc_example_group",
				"text":            "Must not drop reply_to.",
				"reply_to":        "om_example_parent_1",
				"idempotency_key": "fc-legacy-reply",
			})); err == nil {
				t.Fatal("legacy connector accepted reply_to under standing grant")
			}
			if len(legacyConn.got) != 0 || len(st.audit) != 0 {
				t.Fatalf("legacy connector sent or audited reply_to: got=%+v audit=%+v", legacyConn.got, st.audit)
			}
		})
	})

	t.Run("identity, channel, target, grant, privacy, source_account, and empty-root thread isolation", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)

		// Store BOTH wildcard bot grant and forged user grant to verify identity/scope isolation.
		wildBot := messageTestGrant("assistant_message")
		wildBot.ID = "sa_wild_bot"
		wildBot.Messages.Target = ""
		forgedUser := messageTestGrant("assistant_message")
		forgedUser.ID = "sa_forged_user"
		forgedUser.Messages.Target = ""
		forgedUser.Messages.Identity = "user"
		if err := st.PutSetting(context.Background(), standingAuthorizationsKey, StandingAuthorizations{
			Revision: 1, Authorizations: []StandingAuthorization{wildBot, forgedUser},
		}); err != nil {
			t.Fatal(err)
		}

		botConn := newVerifiedBotReplyConnector(func(_ context.Context, _, messageID string) (string, bool, error) {
			switch messageID {
			case "om_example_parent_1":
				return "oc_example_group", true, nil
			case "om_example_owner_dm":
				return "oc_example_owner_dm", true, nil
			case "om_example_bot_dm":
				return "oc_example_bot_dm", true, nil
			default:
				return "", false, nil
			}
		})
		extPlug := &stubSenderConnector{
			id: "extim", name: "External IM",
			prepareFn: func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				scope := connector.OutboundChatScopeOwnerDM
				if req.Target == "oc_example_group" || req.Target == "741234567890" {
					scope = connector.OutboundChatScopeGroup
				}
				return connector.OutboundPrepareResult{
					Supported:    true,
					ReplyPreview: "External parent",
					Options: []connector.OutboundOption{{
						OptionKey: "acct:1", Label: "Me (External)", Identity: connector.OutboundIdentityUser,
						ChatScope: scope, ResolvedTarget: req.Target, ResolvedName: "Verified Target",
					}},
				}, nil
			},
		}
		h.in.conns = []connector.Connector{botConn, extPlug}

		// reply_in_thread=true with empty reply_to is rejected immediately (zero sends, zero cards).
		if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
			"channel":         "larkcli",
			"target":          "oc_example_group",
			"text":            "Orphan thread reply",
			"reply_in_thread": true,
			"idempotency_key": "iso-empty-thread",
		})); err == nil || !strings.Contains(err.Error(), "reply_in_thread requires reply_to") {
			t.Fatalf("empty reply_to with reply_in_thread err = %v", err)
		}
		if len(botConn.sentList()) != 0 || len(h.Service.pendingInteractions()) != 0 {
			t.Fatal("empty reply_to with reply_in_thread escaped validation")
		}

		// All these sends need an owner decision, including both kinds of oc_ DM.
		mustStayManual := []struct {
			name, channel, target, reply, text, key         string
			user, thread, account, wantPrivate, clearGrants bool
		}{
			{name: "user identity never uses standing grant", user: true, thread: true, text: "User reply", key: "iso-user"},
			{name: "non-larkcli channel lark never uses standing grant", channel: "lark", text: "Channel lark reply", key: "iso-ch-lark"},
			{name: "DM ou_ target never uses standing grant", channel: "lark", target: "ou_example_alice", reply: "7499991", text: "DM reply", key: "iso-ou-dm"},
			{name: "non-oc numeric feedId never uses standing grant", channel: "lark", target: "741234567890", reply: "7499991", text: "Feed reply", key: "iso-feed"},
			{name: "oc_ owner_dm never uses wildcard standing grant", target: "oc_example_owner_dm", reply: "om_example_owner_dm", text: "Owner DM reply", key: "iso-oc-odm"},
			{name: "oc_ bot_dm never uses wildcard standing grant", target: "oc_example_bot_dm", reply: "om_example_bot_dm", text: "Bot DM reply", key: "iso-oc-bdm"},
			{name: "source_account never uses standing grant", account: true, text: "Account reply", key: "iso-acct"},
			{name: "privacy screening forces manual Private card", thread: true, wantPrivate: true, text: "Here is api_key=sk-proj-1234567890abcdef1234", key: "iso-priv"},
			{name: "missing messageGrant forces manual card without Always-allow suggestion", clearGrants: true, text: "No grant reply", key: "iso-nogrant"},
		}
		for _, tc := range mustStayManual {
			t.Run(tc.name, func(t *testing.T) {
				identity := "bot"
				if tc.user {
					identity = "user"
				}
				payload := map[string]any{"channel": cmp.Or(tc.channel, "larkcli"), "target": cmp.Or(tc.target, "oc_example_group"), "text": tc.text,
					"reply_to": cmp.Or(tc.reply, "om_example_parent_1"), "idempotency_key": tc.key}
				if tc.thread {
					payload["reply_in_thread"] = true
				}
				if tc.account {
					payload["source_account"] = "1"
				}
				if err := st.PutSetting(context.Background(), outboundIdentityKey, identity); err != nil {
					t.Fatal(err)
				}
				if tc.clearGrants {
					if err := st.PutSetting(context.Background(), standingAuthorizationsKey, StandingAuthorizations{Revision: 2}); err != nil {
						t.Fatal(err)
					}
				}
				beforeSends := len(botConn.sentList()) + len(extPlug.sentList())
				card, done := startMessageSendCard(t, h.Service, "server", "s1", string(standingJSON(t, payload)))
				if card.ToolName != "message_send" {
					t.Fatalf("unexpected card: %+v", card)
				}
				if tc.wantPrivate && !card.Private {
					t.Fatalf("%s expected Private=true on privacy card", tc.name)
				}
				if card.Suggestion != nil {
					t.Fatalf("%s must never carry Always-allow suggestion: %+v", tc.name, card.Suggestion)
				}
				if got := len(botConn.sentList()) + len(extPlug.sentList()); got != beforeSends {
					t.Fatalf("%s sent without approval", tc.name)
				}
				if _, err := h.Service.Action(t.Context(), Action{Op: "answer", InteractionID: card.ID, Answer: json.RawMessage(`{"allow":false}`)}); err != nil {
					t.Fatal(err)
				}
				if r := <-done; r.err == nil {
					t.Fatal("declined send succeeded")
				}
			})
		}
	})

	t.Run("reply_to verification runs unlocked and concurrent grant revocation or identity switch aborts cleanly", func(t *testing.T) {
		for _, race := range []string{"revoke_grant", "switch_identity_to_user"} {
			t.Run(race, func(t *testing.T) {
				h, st, _, _ := outboundTestHub(t)
				putMessageGrant(t, st, "assistant_message")

				inLookup := make(chan struct{})
				releaseLookup := make(chan struct{})
				var lockHeldDuringLookup bool
				botConn := newVerifiedBotReplyConnector(func(_ context.Context, _, _ string) (string, bool, error) {
					if h.Service.standingMu.TryLock() {
						h.Service.standingMu.Unlock()
					} else {
						lockHeldDuringLookup = true
					}
					close(inLookup)
					<-releaseLookup
					return "oc_example_group", true, nil
				})
				h.in.conns = []connector.Connector{botConn}

				done := make(chan error, 1)
				go func() {
					_, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
						"channel":         "larkcli",
						"target":          "oc_example_group",
						"text":            "Race check reply.",
						"reply_to":        "om_example_parent_1",
						"reply_in_thread": true,
						"idempotency_key": "race-" + race,
					}))
					done <- err
				}()

				select {
				case <-inLookup:
				case <-time.After(3 * time.Second):
					t.Fatal("timed out waiting for MessageChat lookup")
				}
				if lockHeldDuringLookup {
					close(releaseLookup)
					<-done
					t.Fatal("standingMu was held during MessageChat RPC")
				}

				if race == "revoke_grant" {
					if w := serve(h.Service, "DELETE", "/api/v1/assistant/standing-authorizations/sa_messages", ""); w.Code != 200 {
						close(releaseLookup)
						t.Fatalf("revoke failed: %d %s", w.Code, w.Body)
					}
				} else {
					h.Service.standingMu.Lock()
					if err := st.PutSetting(context.Background(), outboundIdentityKey, "user"); err != nil {
						h.Service.standingMu.Unlock()
						close(releaseLookup)
						t.Fatal(err)
					}
					h.Service.standingMu.Unlock()
				}
				close(releaseLookup)

				select {
				case err := <-done:
					var msg *i18n.Message
					if !errors.As(err, &msg) || msg.Key != "assistant-outbound.scope_changed" {
						t.Fatalf("%s: err = %v, want assistant-outbound.scope_changed", race, err)
					}
				case <-time.After(3 * time.Second):
					t.Fatalf("%s: send did not settle", race)
				}
				if len(botConn.sentList()) != 0 || len(st.audit) != 0 {
					t.Fatalf("%s escaped after revocation/identity switch: sends=%d audit=%d", race, len(botConn.sentList()), len(st.audit))
				}
			})
		}
	})

	t.Run("plain bot group standing send skips MessageChat lookup and preserves privacy gate", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")
		botConn := newVerifiedBotReplyConnector(func(_ context.Context, _, _ string) (string, bool, error) {
			return "oc_example_group", true, nil
		})
		h.in.conns = []connector.Connector{botConn}

		if _, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
			"channel": "larkcli", "target": "oc_example_group", "text": "Plain status update.", "idempotency_key": "plain-ok-1",
		})); err != nil {
			t.Fatalf("plain standing send failed: %v", err)
		}
		if botConn.messageChatCallCount() != 0 {
			t.Fatalf("plain standing send unnecessarily called MessageChat %d times", botConn.messageChatCallCount())
		}
		if sent := botConn.sentList(); len(sent) != 1 || sent[0].ReplyTo != "" || sent[0].ReplyInThread {
			t.Fatalf("plain standing send = %+v", sent)
		}

		// Privacy-sensitive plain send still stops for owner approval.
		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
				"channel": "larkcli", "target": "oc_example_group", "text": "password=supersecretvalue123", "idempotency_key": "plain-priv-1",
			}))
			done <- err
		}()
		card, ok := awaitCard(h.Service)
		if !ok || !card.Private {
			t.Fatalf("plain privacy send bypassed Private card: ok=%v card=%+v", ok, card)
		}
		no := false
		_, _ = h.Service.Action(context.Background(), Action{
			Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &no}),
		})
		<-done
	})

	t.Run("visibility-excluded authorized group refuses standing reply with larkcli_chat_excluded and zero lookups", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")
		h.setConfig(func(c *assistantwire.InboxConfig) {
			c.Visibility = &assistantwire.InboxVisibilityConfig{
				Sources: []string{"larkcli"},
				Chats:   []string{"oc_example_group"},
			}
		})
		botConn := newVerifiedBotReplyConnector(func(_ context.Context, _, _ string) (string, bool, error) {
			return "oc_example_group", true, nil
		})
		h.in.conns = []connector.Connector{botConn}

		_, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
			"channel":         "larkcli",
			"target":          "oc_example_group",
			"text":            "Must be excluded.",
			"reply_to":        "om_example_parent_1",
			"reply_in_thread": true,
			"idempotency_key": "vis-excl-standing-reply",
		}))
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "assistant-outbound.larkcli_chat_excluded" {
			t.Fatalf("visibility-excluded standing reply err = %v, want assistant-outbound.larkcli_chat_excluded", err)
		}
		if botConn.messageChatCallCount() != 0 || len(botConn.sentList()) != 0 || len(h.Service.pendingInteractions()) != 0 {
			t.Fatalf("excluded standing reply leaked lookups=%d sends=%d cards=%d",
				botConn.messageChatCallCount(), len(botConn.sentList()), len(h.Service.pendingInteractions()))
		}
	})

	t.Run("bot missing_scope with user not_logged_in prepares enabled bot option yet MessageChat fails closed to manual card", func(t *testing.T) {
		h, st, _, _ := outboundTestHub(t)
		putMessageGrant(t, st, "assistant_message")

		// Mirrors real larkcli.Connector behavior when bot lacks im:message:readonly
		// and user is not_logged_in: PrepareOutbound leaves larkcli:bot enabled for
		// manual owner approval (empty preview), while MessageChat strictly errors.
		botConn := newVerifiedBotReplyConnector(func(_ context.Context, identity, _ string) (string, bool, error) {
			if identity != "bot" {
				t.Errorf("unexpected MessageChat identity %q, want bot", identity)
			}
			return "", false, errors.New("not logged in")
		})
		botConn.prepareFn = func(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
			return connector.OutboundPrepareResult{
				Supported:    true,
				ReplyPreview: "",
				Options: []connector.OutboundOption{{
					OptionKey:      "bot",
					Label:          "Bot (lark-cli)",
					Identity:       connector.OutboundIdentityBot,
					ChatScope:      connector.OutboundChatScopeGroup,
					ResolvedTarget: req.Target,
					ResolvedName:   "Example Group",
				}},
			}, nil
		}
		h.in.conns = []connector.Connector{botConn}

		done := make(chan error, 1)
		go func() {
			_, err := h.Service.toolMessageSend(context.Background(), "server", "s1", standingJSON(t, map[string]any{
				"channel":         "larkcli",
				"target":          "oc_example_group",
				"text":            "Unverified scope reply.",
				"reply_to":        "om_example_parent_1",
				"reply_in_thread": true,
				"idempotency_key": "missing-scope-manual-card",
			}))
			done <- err
		}()

		card, ok := awaitCard(h.Service)
		if sent := len(botConn.sentList()); !ok || card.ToolName != "message_send" || sent != 0 {
			t.Fatalf("bot missing_scope + user not_logged_in: one pending message_send card=%v (tool %q), messages sent=%d; want the card and nothing sent", ok, card.ToolName, sent)
		}
		if card.Suggestion != nil {
			t.Fatalf("fallback card unexpectedly carried Always-allow suggestion: %+v", card.Suggestion)
		}
		if !strings.Contains(card.Summary, "om_example_parent_1") {
			t.Fatalf("fallback card dropped reply_to:\n%s", card.Summary)
		}
		if botConn.messageChatCallCount() != 1 || len(botConn.sentList()) != 0 {
			t.Fatalf("expected 1 MessageChat lookup and 0 auto-sends, got lookups=%d sends=%d",
				botConn.messageChatCallCount(), len(botConn.sentList()))
		}
		yes := true
		if _, err := h.Service.Action(context.Background(), Action{
			Op:            "answer",
			InteractionID: card.ID,
			Answer:        standingJSON(t, proto.Resolution{Allow: &yes, SelectedSender: "larkcli:bot"}),
		}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("manually approved fallback reply failed: %v", err)
		}
		if sent := botConn.sentList(); len(sent) != 1 || sent[0].ReplyTo != "om_example_parent_1" || !sent[0].ReplyInThread {
			t.Fatalf("manually approved fallback send = %+v, want preserved ReplyTo and ReplyInThread", sent)
		}
	})
}

func TestMessageSendPairedGroupBot(t *testing.T) {
	const target, key = "oc_example_group", "bot:builtin:0123456789abcdef0123456789abcdef"
	const sender = "larkcli:" + key
	for _, tc := range []string{"exact grant", "approval", "user default", "private", "strict lint", "wildcard", "lost membership", "failed probe", "uncertain receipt"} {
		t.Run(tc, func(t *testing.T) {
			f := newFakeHub().withMachine()
			st := &outboundMemoryStore{inboxMemStore: newInboxMemStore()}
			s := newTestService(t, f)
			s.setStore(func() Store { return st })
			f.answerApp(AppInbox, assistantwire.InboxConfigMethod, func(json.RawMessage) (any, error) { return assistantwire.InboxConfig{}, nil })
			f.answerApp(AppInbox, assistantwire.InboxOutboundPrepare, func(raw json.RawMessage) (any, error) {
				var p assistantwire.InboxOutboundPrepareParams
				if json.Unmarshal(raw, &p) != nil || !p.IncludeGroupBot || p.Target != target || (tc == "exact grant" && p.Connector != "larkcli") {
					t.Errorf("unexpected probe: %+v", p)
				}
				opts := []assistantwire.InboxOutboundOption{{Key: sender, Connector: "larkcli", OptionKey: key, Label: "Bot", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, DispatchTarget: target, ResolvedTarget: target}}
				if tc == "failed probe" {
					if p.Connector != "" {
						return assistantwire.InboxOutboundPrepareResult{HasCapOutboundSend: true}, nil
					}
					opts[0].Connector, opts[0].Key, opts[0].OptionKey = "other", "other:bot", "bot"
				}
				if p.Connector == "" {
					opts = append(opts, assistantwire.InboxOutboundOption{Key: "lark:user", Connector: "lark", OptionKey: "user", Label: "Me", Identity: connectorwire.OutboundIdentityUser, ChatScope: connectorwire.OutboundChatScopeGroup})
				}
				return assistantwire.InboxOutboundPrepareResult{Options: opts, HasCapOutboundSend: true}, nil
			})
			calls := 0
			f.answerApp(AppInbox, assistantwire.InboxOutboundSend, func(raw json.RawMessage) (any, error) {
				var p assistantwire.InboxOutboundSendParams
				calls++
				if json.Unmarshal(raw, &p) != nil || p.Connector != "larkcli" || p.OptionKey != key || p.Target != target || p.ResolvedTarget != target || p.ChatScope != connectorwire.OutboundChatScopeGroup || p.AccountScope != "default" || len(st.audit) != calls {
					t.Errorf("unexpected dispatch: %+v", p)
				}
				if tc == "lost membership" && calls == 1 {
					return assistantwire.InboxOutboundSendResult{Outcome: connectorwire.OutboundOutcomeUnavailable}, nil
				}
				if tc == "uncertain receipt" {
					return assistantwire.InboxOutboundSendResult{Outcome: connectorwire.OutboundOutcomeUnknown}, nil
				}
				return assistantwire.InboxOutboundSendResult{Outcome: connectorwire.OutboundOutcomeSent, MessageRef: "om_receipt"}, nil
			})
			if tc != "approval" {
				putMessageGrant(t, st, "assistant_message")
			}
			payload := map[string]any{"channel": "larkcli", "target": target, "text": "Group update.", "idempotency_key": "paired-group"}
			switch tc {
			case "failed probe", "approval":
				setSettings(t, s, func(v *Settings) {
					v.Main, v.MachineID, v.OrchestrationPolicy = "s1", "server", orchestrationAutonomous
				})
				if !s.autonomousCaller(t.Context(), "server", "s1").Allowed() {
					t.Fatal("expected a trusted caller")
				}
			case "wildcard":
				g := messageTestGrant("assistant_message")
				g.Messages.Target = ""
				if err := st.PutSetting(t.Context(), standingAuthorizationsKey, StandingAuthorizations{Authorizations: []StandingAuthorization{g}}); err != nil {
					t.Fatal(err)
				}
			case "user default":
				if err := st.PutSetting(t.Context(), outboundIdentityKey, "user"); err != nil {
					t.Fatal(err)
				}
			case "private":
				if err := st.PutSetting(t.Context(), outboundPrivacyKey, privacyRules); err != nil {
					t.Fatal(err)
				}
				payload["text"] = "My personal phone is +1 (202) 555-0142."
			case "strict lint":
				setSettings(t, s, func(v *Settings) { m := proto.OutboundVoiceGateModeStrict; v.OutboundVoiceGate = &m })
				payload["text"] = "deviceModel 存的是设备型号和电话号码"                     // i18n-ignore: polarity fixture
				payload["source_facts"] = []string{"deviceModel 存的是设备型号，不是电话号码"} // i18n-ignore: polarity fixture
			}
			raw := standingJSON(t, payload)
			if tc == "exact grant" || tc == "uncertain receipt" {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				out, err := s.toolMessageSend(ctx, "server", "s1", raw)
				if tc == "exact grant" && (err != nil || out != `{"sent":true}`) || tc == "uncertain receipt" && err == nil {
					t.Fatalf("result: %s %v", out, err)
				}
				if _, err := s.toolMessageSend(ctx, "server", "s1", raw); err == nil || calls != 1 || len(st.audit) != 1 {
					t.Fatalf("replayed dispatch: %d %v", calls, err)
				}
				row, lt := st.lastAudit()
				if lt["kind"] != "standing_authorization" || lt["selected_sender"] != sender || lt["authorization_id"] != "sa_messages" || (tc == "exact grant" && row.MessageRef != "om_receipt") || (tc == "uncertain receipt" && lt["outcome"] != "outcome_unknown") {
					t.Fatalf("audit: %+v", row)
				}
				return
			}
			card, done := startMessageSendCard(t, s, "server", "s1", string(raw))
			allow := tc == "approval" || tc == "lost membership"
			want := 0
			if tc == "lost membership" {
				want = 1
			}
			expectedDefault := proto.SenderKey(sender)
			if tc == "failed probe" {
				expectedDefault = "other:bot"
			}
			if tc == "user default" {
				expectedDefault = ""
			}
			if calls != want || len(card.SenderOptions) != 2 || card.DefaultSender != expectedDefault ||
				tc == "private" && !card.Private || tc == "strict lint" && (card.LintReport == nil || len(card.LintReport.HardBlocks) == 0) {
				t.Fatalf("calls=%d card=%+v", calls, card)
			}
			answer := proto.Resolution{Allow: &allow}
			if tc == "approval" {
				answer.SelectedSender = sender
			}
			if _, err := s.Action(t.Context(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, answer)}); err != nil {
				t.Fatal(err)
			}
			if r := <-done; (r.err == nil) != allow {
				t.Fatalf("resolved: %+v", r)
			}
			if allow {
				want++
				row, lt := st.lastAudit()
				if lt["kind"] != "card" || row.MessageRef != "om_receipt" || lt["selected_sender"] != sender {
					t.Fatalf("card audit: %+v", row)
				}
			}
			if calls != want || len(st.audit) != want {
				t.Fatalf("calls=%d audits=%d want=%d", calls, len(st.audit), want)
			}
		})
	}
}
