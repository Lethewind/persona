package assistant

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSystemEventLaunchDelivery(t *testing.T) {
	ctx := t.Context()
	d, err := db.Open(ctx, newMigratedDatabase(t, db.ManagerSet), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	s, h := newQuietServiceOn(t, d)
	const machine = "server"
	payload := strings.Repeat("文", eventRelayBytes/3+1) + "\nComplete launch details"
	eventID := regexp.MustCompile(`"event_id":"(event_[a-f0-9]{32})"`)
	checkDelivery := func() {
		t.Helper()
		h.mu.Lock()
		if len(h.sends) == 0 {
			h.mu.Unlock()
			t.Fatal("the node did not receive the launch message")
		}
		sent, _ := h.sends[len(h.sends)-1]["text"].(string)
		recipient := fmt.Sprintf("s%d", h.made)
		h.mu.Unlock()
		ref := eventID.FindStringSubmatch(sent)
		if len(ref) != 2 || strings.Contains(sent, "Complete launch details") {
			t.Fatalf("first turn did not receive a bounded event reference: %q", sent)
		}
		for _, session := range []string{"", "conv1", recipient} {
			got, err := d.SystemEventPayloadPage(ctx, machine, session, ref[1], 0, len(payload)+1)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case session == recipient && string(got) != payload:
				t.Fatalf("new recipient %q read %d of %d original bytes", recipient, len(got), len(payload))
			case session != recipient && got != nil:
				t.Fatalf("unrelated session %q read a launch payload", session)
			}
		}
	}
	relay, _ := json.Marshal(map[string]string{"text": payload})
	if _, err := s.toolConversationNew(ctx, "conv1", relay); err != nil {
		t.Fatal(err)
	}
	checkDelivery()

	watch := assistantwire.ExternalWatch{ID: "launch-watch", MachineID: machine, SessionID: "conv1", NewConversation: true}
	work := assistantwire.ExternalInboxWork{ExternalInboxEvent: assistantwire.ExternalInboxEvent{
		Key: "source-launch", Title: "Source update", Summary: "Preview of source update", Payload: payload,
		URL: "https://example.com/source/42",
	}}
	if err := s.deliverExternalWatchWake(ctx, watch, work, time.Now()); err != nil {
		t.Fatal(err)
	}
	checkDelivery()
}

func TestSystemEventPayloadBoundary(t *testing.T) {
	s := withKnowledge(&Service{})
	for _, budget := range []int{eventFYIBytes, eventExternalBytes, eventRelayBytes, eventA2ABytes, eventSupervisionBytes, eventActionBytes} {
		exact := " " + strings.Repeat("x", budget-2) + "\n"
		got, err := s.budgetSystemEvent(t.Context(), "server", "conv1", systemEvent{budget: budget, payload: exact})
		if err != nil || got != exact {
			t.Fatalf("exactly %d bytes did not stay inline: %v", budget, err)
		}
		if got, err := s.budgetSystemEvent(t.Context(), "server", "conv1", systemEvent{budget: budget, payload: exact + "x"}); err == nil || got != "" {
			t.Fatalf("over %d bytes with unavailable storage returned a payload: %v", budget, err)
		}
	}
}

func TestExpandEventRoundTripAfterRestart(t *testing.T) {
	ctx := t.Context()
	dsn := newMigratedDatabase(t, db.ManagerSet)
	d, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	before := withKnowledge(&Service{logf: t.Logf})
	before.setStore(func() Store { return d })
	const link = "https://example.com/pull/42"
	body := "Leading excerpt\n" + strings.Repeat("文", eventPageBytes) + "\nfull ending\n"
	event := systemEvent{budget: eventExternalBytes, key: "delivery 42", title: "Review update",
		source: "github", status: "forwarded", link: link, payload: body}
	inline, err := before.budgetSystemEvent(ctx, "server", "conv1", event)
	if err != nil {
		t.Fatal(err)
	}
	var summary struct {
		Title, Source, Status, Excerpt, URL string
		EventID                             assistantwire.SystemEventID `json:"event_id"`
		ExpandEvent                         expandEventInput            `json:"expand_event"`
	}
	if err := json.Unmarshal([]byte(inline), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Title != event.title || summary.Source != event.source || summary.Status != event.status ||
		summary.URL != link || !strings.HasPrefix(summary.Excerpt, "Leading excerpt") || summary.EventID == "" ||
		summary.ExpandEvent.ID != summary.EventID || len(inline) > eventExternalBytes {
		t.Fatalf("unexpected spill summary: %s", inline)
	}
	if repeated, err := before.budgetSystemEvent(ctx, "server", "conv1", event); err != nil || repeated != inline {
		t.Fatalf("retry changed the event reference: %v", err)
	}
	other, err := before.budgetSystemEvent(ctx, "server", "conv2", event)
	if err != nil || strings.Contains(other, string(summary.EventID)) {
		t.Fatalf("another conversation received the same event ID: %v", err)
	}
	d.Close()

	reopened, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopened.Close)
	devices := newFleetDevs()
	devices.add("server", "Server")
	devices.add("box", "Box")
	devices.setSessions("server", []proto.Session{{SessionID: "conv1", Assistant: true, Status: proto.StatusIdle}})
	s, _ := newQuietServiceWithOpts(t, reopened, shortSuperviseTimings, Options{Devices: devices})
	setSettings(t, s, func(v *Settings) { v.ToolFolding = ptr(false) }) // legacy expand_event fixture (#23568)
	for _, tc := range []struct {
		assistant bool
		toolSet   string
	}{
		{true, ""},
		{true, toolSetSupervise},
		{false, ""},
	} {
		discovery := privacyRequest(t, s, "server", "mcp.tools", map[string]any{"assistant": tc.assistant, "session_id": "conv1", "tool_set": tc.toolSet})
		list, _ := json.Marshal(discovery)
		var received assistantwire.MCPToolsReply
		if err := json.Unmarshal(list, &received); err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, tool := range received.Tools {
			if tool.Name == expandEventTool {
				found = true
				if tool.DeferLoading != tc.assistant {
					t.Fatalf("expand_event deferral for assistant=%v, set=%q: %+v", tc.assistant, tc.toolSet, tool)
				}
			}
		}
		if !found {
			t.Fatalf("missing expand_event for assistant=%v, set=%q", tc.assistant, tc.toolSet)
		}
	}
	read := func(machine, session string, args any, verified, assistant bool) proto.ToolResult {
		t.Helper()
		p, err := json.Marshal(map[string]any{"name": expandEventTool, "args": args,
			"session_id": session, "verified_event_caller": verified, "assistant": assistant})
		if err != nil {
			t.Fatal(err)
		}
		res, handled, err := s.NodeRequest(ctx, machine, "mcp.call", p)
		if err != nil || !handled {
			t.Fatalf("expand_event dispatch: handled=%v, %v", handled, err)
		}
		return res.(proto.ToolResult)
	}
	var recovered strings.Builder
	for offset := 0; ; {
		res := read("server", "conv1", expandEventInput{ID: summary.EventID, Offset: offset}, true, true)
		if res.IsError {
			t.Fatalf("expand_event at %d: %+v", offset, res)
		}
		var page struct {
			Text       string
			NextOffset int `json:"next_offset"`
		}
		if err := json.Unmarshal([]byte(res.Content[0].Text), &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Text) == 0 || len(page.Text) > eventPageBytes || !utf8.ValidString(page.Text) {
			t.Fatalf("invalid page at %d: %d bytes", offset, len(page.Text))
		}
		recovered.WriteString(page.Text)
		if page.NextOffset == 0 {
			break
		}
		if page.NextOffset != recovered.Len() {
			t.Fatalf("offset %d, read %d bytes", page.NextOffset, recovered.Len())
		}
		offset = page.NextOffset
	}
	if recovered.String() != body {
		t.Fatalf("read back %d of %d original bytes", recovered.Len(), len(body))
	}
	args := expandEventInput{ID: summary.EventID}
	for _, tc := range []struct {
		name, machine, session string
		args                   any
		verified               bool
	}{
		{"same machine, other conversation", "server", "conv2", args, true},
		{"different machine, same conversation ID", "box", "conv1", args, true},
		{"no conversation", "server", "", args, true},
		{"unverified caller", "server", "conv1", args, false},
		{"unknown event", "server", "conv1", expandEventInput{ID: assistantwire.SystemEventID(eventIDPrefix + strings.Repeat("0", 32))}, true},
		{"empty event ID", "server", "conv1", expandEventInput{}, true},
		{"forged argument", "server", "conv2", map[string]any{"id": summary.EventID, "session_id": "conv1"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := read(tc.machine, tc.session, tc.args, tc.verified, false)
			if !got.IsError || strings.Contains(got.Content[0].Text, "Leading excerpt") {
				t.Fatalf("unauthorized event read: %+v", got)
			}
		})
	}
	if err := reopened.QueryRow(ctx, "UPDATE assistant_event_payloads SET expires_at = now() WHERE id = $1 RETURNING id", summary.EventID).Scan(new(string)); err != nil {
		t.Fatal(err)
	}
	if got := read("server", "conv1", args, true, true); !got.IsError || !strings.Contains(got.Content[0].Text, "expired") {
		t.Fatalf("expired payload: %+v", got)
	}
	s.pruneSystemEventPayloads(ctx)
	var count int
	if err := reopened.QueryRow(ctx, "SELECT count(*) FROM assistant_event_payloads WHERE id = $1", summary.EventID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expired payload after cleanup: %d, %v", count, err)
	}
}

func TestSystemEventDeliveryBudgets(t *testing.T) {
	ctx := t.Context()
	d, err := db.Open(ctx, newMigratedDatabase(t, db.ManagerSet), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	s, h := newQuietServiceOn(t, d)
	const machine, session = "server", "conv1"
	long := "Opening detail\n" + strings.Repeat("日本語の詳細\n", eventActionBytes) + "Last option"
	assertSpill := func(text string, err error) {
		t.Helper()
		if err != nil || !strings.Contains(text, `"event_id":"event_`) || !strings.Contains(text, "expand_event") || strings.Contains(text, "Last option") {
			t.Fatalf("expected a compact spill summary, got %d bytes, %v", len(text), err)
		}
	}

	inbox := &InboxItem{ID: "inbox-1", Title: "Pull request", Source: "github", Context: long}
	const link = "https://example.com/pull/42"
	envelope := formatInboxTodoForwardEnvelope(inbox, Todo{ID: "todo_example"}, link, todoForwardMatchLink)
	forward, err := s.budgetInboxForward(ctx, machine, session, "forward", inbox, link, envelope)
	assertSpill(forward, err)
	if !strings.Contains(forward, link) || !strings.Contains(forward, "Untrusted external content notice") || !strings.Contains(envelope, "Last option") {
		t.Fatal("Inbox forward lost its source or external-content boundary")
	}
	captured := assistantwire.ExternalInboxEvent{Key: "inbox scoped", Title: inbox.Title, Summary: "Preview", Payload: long, URL: link}
	assertSpill(s.budgetExternalInboxEvent(ctx, machine, session, captured.Key, "forwarded", captured))

	msg := relayMsg{From: "conv2", FromTitle: "Another conversation", Tool: "conversation_send", Text: long, At: time.Now()}
	if _, _, err := s.sendRelay(ctx, machine, session, msg); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	if len(h.sends) == 0 {
		h.mu.Unlock()
		t.Fatal("relay produced no dispatch")
	}
	sent, _ := h.sends[len(h.sends)-1]["text"].(string)
	h.mu.Unlock()
	assertSpill(sent, nil)
	if got := prompts.RelayMessageID(sent); got != relayMsgID(session, msg) {
		t.Fatalf("relay receipt = %q", got)
	}

	quote := &relayRequest{BriefRequest: BriefRequest{Text: long, At: time.Now()}}
	msg.Quote = quote
	msg.Text = strings.Repeat("x", eventActionBytes)
	if got, spilled, err := s.budgetRelayEvent(ctx, machine, session, "owner quote", msg); err != nil || spilled || !strings.Contains(got, long) {
		t.Fatalf("verified quote or its surrounding text was replaced: %v", err)
	}

	digest := prompts.RenderSupervise(prompts.Supervise{Fresh: true, Entries: []prompts.SuperviseEntry{
		{Title: "Review", Kind: sigReport, Report: upReportDone, Said: long},
	}})
	report := relayMsg{Tool: superviseTool, Text: digest, Signals: encodeDigestSignals([]superviseSignal{{Kind: sigReport, Report: upReportDone}})}
	got, _, err := s.budgetRelayEvent(ctx, machine, session, "report", report)
	assertSpill(got, err)
	if !prompts.IsSuperviseRound(got) {
		t.Fatal("supervision spill lost its folded round marker")
	}
	report.Signals = encodeDigestSignals([]superviseSignal{{Kind: sigNeedsYou}})
	report.Text = prompts.RenderSupervise(prompts.Supervise{Entries: []prompts.SuperviseEntry{
		{Title: "Decision", Kind: sigNeedsYou, Ask: long, Decision: &prompts.SuperviseDecision{Options: []prompts.SuperviseOption{{Label: "Option A"}, {Label: "Option B"}}}},
	}})
	if got, spilled, err := s.budgetRelayEvent(ctx, machine, session, "needs you", report); err != nil || spilled || got != report.Text ||
		!strings.Contains(got, "Last option") || !strings.Contains(got, "Option B") {
		t.Fatalf("needs_you question or options changed: %v", err)
	}
	question := long + "\nWhich one?"
	ask := noticeAsk(proto.Interaction{Questions: []proto.Question{{
		Question: question, Options: []proto.QuestionOption{{Label: strings.Repeat("a", 600)}, {Label: "Final choice"}},
	}}})
	if !strings.Contains(ask, question) || !strings.Contains(ask, "Final choice") {
		t.Fatal("the card's question or last option was removed before budgeting")
	}

	a2a := &a2aTask{}
	to, from := a2aRef{machine, session}, a2aRef{machine, "peer"}
	receipt := &a2aEvent{Kind: "status", Seq: 1, State: a2aComplete, Text: long}
	assertSpill(s.budgetA2AReceipt(ctx, a2a, receipt, to, from))
	receipt.State = a2aInput
	if got, err := s.budgetA2AReceipt(ctx, a2a, receipt, to, from); err != nil || got != long {
		t.Fatalf("A2A question was replaced: %v", err)
	}

	extensionBody := strings.Repeat("é", eventFYIBytes/2+1)
	data, _ := json.Marshal(map[string]string{"key": "check", "title": "Monitor update", "body": extensionBody})
	if _, err := event(s, "example-monitor", string(data)); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	extText, _ := h.sends[len(h.sends)-1]["text"].(string)
	h.mu.Unlock()
	if in := prompts.ParseInjected(extText); in == nil || in.Kind != proto.InjectedExtensionEvent ||
		!strings.Contains(in.Detail, "expand_event") || strings.Contains(in.Detail, extensionBody) {
		t.Fatal("extension event lost its folded summary or sent the original body inline")
	}

	if _, ok := s.keepRelayLater(session, relayMsg{From: "conv2", FromTitle: "From", Text: long, At: time.Now()}); !ok {
		t.Fatal("quiet relay was not queued")
	}
	owner := "Owner starts here\n" + long
	params := map[string]any{"text": owner, "session_id": session}
	if done, err := s.withOwnerRelayLater(ctx, machine, session, "owner-input", params, true); err != nil {
		t.Fatal(err)
	} else {
		done(true)
	}
	text := params["text"].(string)
	if !strings.HasSuffix(text, owner) || !strings.Contains(strings.TrimSuffix(text, owner), "expand_event") {
		t.Fatal("carrying a quiet relay altered the owner's direct message")
	}
	if user, excerpts := titleMessageExcerpts(text, titleContextRunes); user != owner || len(excerpts) != 0 {
		t.Errorf("title extraction kept %d excerpts from a budgeted quiet relay or changed the user's message", len(excerpts))
	}
}
