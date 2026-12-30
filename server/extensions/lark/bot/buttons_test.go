package bot

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

type pressHost struct {
	calls  []wire.ChannelPressParams
	result wire.ChannelPressResult
	err    error
}

func (h *pressHost) ChannelReceive(context.Context, string, wire.ChannelMessage) error { return nil }
func (h *pressHost) ChannelPress(_ context.Context, p wire.ChannelPressParams) (wire.ChannelPressResult, error) {
	h.calls = append(h.calls, p)
	return h.result, h.err
}

func cardEvent(actionValue map[string]any, operator, messageID string) []byte {
	ev := map[string]any{
		"schema": "2.0",
		"header": map[string]any{"event_type": "card.action.trigger", "app_id": testAppID},
		"event": map[string]any{
			"operator": map[string]any{"open_id": operator},
			"action":   map[string]any{"tag": "button", "value": actionValue},
			"context":  map[string]any{"open_message_id": messageID, "open_chat_id": "oc_dm"},
		},
	}
	b, _ := json.Marshal(ev)
	return b
}

func TestButtonsRenderInOrderWithHostValues(t *testing.T) {
	ask := &wire.ChannelAsk{Token: "tok-1", Actions: []wire.MessagingAction{
		{ID: "allow", Title: "Allow"},
		{ID: "always", Title: "Always", Confirm: "Always allow this?"},
		{ID: "deny", Title: "Deny", Destructive: true},
	}}
	card, err := renderCard("Question body", ask)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(card, "Question body") {
		t.Fatal("question text missing")
	}
	allow := strings.Index(card, `"allow"`)
	always := strings.Index(card, `"always"`)
	deny := strings.Index(card, `"deny"`)
	if allow < 0 || always < 0 || deny < 0 || !(allow < always && always < deny) {
		t.Fatalf("actions not rendered in order: %d %d %d", allow, always, deny)
	}
	if !strings.Contains(card, `"tok-1"`) {
		t.Fatal("token missing from callback value")
	}
	if !strings.Contains(card, `"type":"callback"`) {
		t.Fatal("callback behavior missing")
	}
}

func TestOwnerPressIsReportedAndNotApprovedByPlugin(t *testing.T) {
	host := &pressHost{result: wire.ChannelPressResult{Status: "answered", Text: "ok"}}
	feishu := newFeishuFake(t)
	s := buildService(t, feishu, newFakeRecords(), host)

	payload := cardEvent(map[string]any{"token": "tok-1", "action": "allow"}, testOwnerOpenID, "om_card_1")
	data, err := s.handlePayload(context.Background(), payload)
	if err != nil {
		t.Fatal(err)
	}
	if data == nil || !strings.Contains(string(data), "toast") {
		t.Fatalf("expected toast ack, got %s", data)
	}
	if len(host.calls) != 1 {
		t.Fatalf("press calls = %d", len(host.calls))
	}
	p := host.calls[0]
	if p.MessageID != "om_card_1" || p.Token != "tok-1" || p.Action != "allow" || !p.Owner {
		t.Fatalf("bad press params: %+v", p)
	}
}

func TestNonOwnerPressNotReported(t *testing.T) {
	host := &pressHost{result: wire.ChannelPressResult{Status: "answered"}}
	s := buildService(t, newFeishuFake(t), newFakeRecords(), host)
	payload := cardEvent(map[string]any{"token": "tok-1", "action": "allow"}, "ou_intruder", "om_card_1")
	if _, err := s.handlePayload(context.Background(), payload); err != nil {
		t.Fatal(err)
	}
	if len(host.calls) != 0 {
		t.Fatalf("non-owner press forwarded: %+v", host.calls)
	}
}

func TestForgedAndIncompleteCallbacksIgnored(t *testing.T) {
	host := &pressHost{result: wire.ChannelPressResult{Status: "over"}}
	s := buildService(t, newFeishuFake(t), newFakeRecords(), host)

	for _, payload := range [][]byte{
		cardEvent(map[string]any{"token": "tok-1"}, testOwnerOpenID, "om_card_1"),           // no action
		cardEvent(map[string]any{"action": "allow"}, testOwnerOpenID, "om_card_1"),          // no token
		cardEvent(map[string]any{"token": "tok-1", "action": "allow"}, testOwnerOpenID, ""), // no message
		[]byte(`{"header":{"event_type":"card.action.trigger"},"event":{}}`),
	} {
		if _, err := s.handlePayload(context.Background(), payload); err != nil {
			t.Fatal(err)
		}
	}
	if len(host.calls) != 0 {
		t.Fatalf("forged callbacks forwarded: %d", len(host.calls))
	}
}

func TestConfirmThenConfirmedPress(t *testing.T) {
	host := &pressHost{
		result: wire.ChannelPressResult{Status: wire.ChannelPressStatusConfirm, Text: "Confirm?"},
	}
	s := buildService(t, newFeishuFake(t), newFakeRecords(), host)
	value := map[string]any{"token": "tok-1", "action": "always"}

	// First press: host asks for confirmation; plugin does not count it.
	if _, err := s.handlePayload(context.Background(), cardEvent(value, testOwnerOpenID, "om_card_1")); err != nil {
		t.Fatal(err)
	}
	if len(host.calls) != 1 || host.calls[0].Confirmed {
		t.Fatalf("first press should be unconfirmed: %+v", host.calls)
	}

	// Second press of the same action carries confirmed=true.
	host.result = wire.ChannelPressResult{Status: "answered", Text: "done"}
	if _, err := s.handlePayload(context.Background(), cardEvent(value, testOwnerOpenID, "om_card_1")); err != nil {
		t.Fatal(err)
	}
	if len(host.calls) != 2 || !host.calls[1].Confirmed {
		t.Fatalf("second press should be confirmed: %+v", host.calls)
	}
}

func TestRepeatedClicksEachReportedButPluginDecidesNothing(t *testing.T) {
	host := &pressHost{result: wire.ChannelPressResult{Status: "over", Text: "closed"}}
	s := buildService(t, newFeishuFake(t), newFakeRecords(), host)
	payload := cardEvent(map[string]any{"token": "tok-1", "action": "allow"}, testOwnerOpenID, "om_card_1")
	for i := 0; i < 3; i++ {
		if _, err := s.handlePayload(context.Background(), payload); err != nil {
			t.Fatal(err)
		}
	}
	if len(host.calls) != 3 {
		t.Fatalf("each click is reported once: %d calls", len(host.calls))
	}
	// The plugin has no approval state of its own; the host's status is merely rendered.
}
