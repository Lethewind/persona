package bot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func cardEventChat(value map[string]any, operator, messageID, chatID string) []byte {
	ev := map[string]any{
		"schema": "2.0",
		"header": map[string]any{"event_type": "card.action.trigger", "app_id": testAppID},
		"event": map[string]any{
			"operator": map[string]any{"open_id": operator},
			"action":   map[string]any{"tag": "button", "value": value},
			"context": map[string]any{
				"open_message_id": messageID, "open_chat_id": chatID,
			},
		},
	}
	b, _ := json.Marshal(ev)
	return b
}

func TestBlankRefRejectedBeforeReceipt(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})
	_, err := s.send(context.Background(), sendParams("   ", "hi", ""))
	if err == nil {
		t.Fatal("blank ref must be rejected")
	}
	if sends, _, _, _, _ := feishu.counts(); sends != 0 {
		t.Fatalf("platform calls = %d, want 0", sends)
	}
	if raw := recs.get(receiptCollection, receiptKeyOf("   ")); len(raw) != 0 {
		t.Fatal("no receipt key should be created for a blank ref")
	}
}

func TestPressFailureAcksNormallyForAppHint(t *testing.T) {
	host := &pressHost{err: errors.New("host down")}
	s := buildService(t, newFeishuFake(t), newFakeRecords(), host)
	data, err := s.handlePayload(context.Background(), cardEvent(
		map[string]any{"token": "t", "action": "allow"}, testOwnerOpenID, "om_1"))
	if err != nil {
		t.Fatalf("press failure must not return an error (would redeliver): %v", err)
	}
	if !strings.Contains(string(data), "Persona App") {
		t.Fatalf("expected App hint toast, got %s", data)
	}
}

func TestPressChatVerification(t *testing.T) {
	feishu := newFeishuFake(t)
	host := &pressHost{result: wire.ChannelPressResult{Status: "answered"}}
	id := &fakeIdentity{owner: testOwnerOpenID, ownerChat: "oc_dm", groups: map[string]bool{}}
	s := buildService(t, feishu, newFakeRecords(), host)
	s.cfg.identity = id.read

	value := map[string]any{"token": "t", "action": "allow"}

	// Enabled private owner chat is allowed.
	if _, err := s.handlePayload(context.Background(), cardEventChat(value, testOwnerOpenID, "om1", "oc_dm")); err != nil {
		t.Fatal(err)
	}
	if len(host.calls) != 1 {
		t.Fatalf("DM press calls = %d", len(host.calls))
	}

	// An unknown group chat without host policy is denied, even for the owner.
	if _, err := s.handlePayload(context.Background(), cardEventChat(value, testOwnerOpenID, "om2", "oc_other")); err != nil {
		t.Fatal(err)
	}
	if len(host.calls) != 1 {
		t.Fatalf("disabled group press must not reach host, calls = %d", len(host.calls))
	}

	// Enabling a group allows conversations, never approval presses.
	id.groups["oc_group_1"] = true
	if _, err := s.handlePayload(context.Background(), cardEventChat(value, testOwnerOpenID, "om3", "oc_group_1")); err != nil {
		t.Fatal(err)
	}
	if len(host.calls) != 1 {
		t.Fatalf("enabled group press calls = %d", len(host.calls))
	}
}

func TestOverAnswersToastWithoutReplacingCard(t *testing.T) {
	feishu := newFeishuFake(t)
	host := &pressHost{result: wire.ChannelPressResult{Status: wire.ChannelPressStatusOver, Text: "answered elsewhere"}}
	s := buildService(t, feishu, newFakeRecords(), host)
	data, err := s.handlePayload(context.Background(), cardEvent(
		map[string]any{"token": "t", "action": "allow"}, testOwnerOpenID, "om_card"))
	if err != nil {
		t.Fatal(err)
	}
	if ups := feishu.updates(); len(ups) != 0 {
		t.Fatalf("over must answer inline without PATCH, got %d updates", len(ups))
	}
	var ack struct {
		Toast map[string]string `json:"toast"`
		Card  json.RawMessage   `json:"card"`
	}
	if err := json.Unmarshal(data, &ack); err != nil {
		t.Fatal(err)
	}
	if ack.Toast["content"] != "answered elsewhere" {
		t.Fatalf("toast must carry the host's ending text: %s", data)
	}
	// No stored body (old/unknown card): the callback must not replace the
	// card with the short ending phrase and race the hub's channel.edit.
	if len(ack.Card) != 0 {
		t.Fatalf("over must not replace the card without its body, got %s", data)
	}
}

// The hub ends the question through channel.edit with the ending plus the original question body
// (channelpace.takeDown). The edit keeps that body and removes the buttons.
func TestEditKeepsQuestionBodyAndRemovesButtons(t *testing.T) {
	feishu := newFeishuFake(t)
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	res, err := s.send(context.Background(), askParams("ref-edit-keeps-body"))
	if err != nil {
		t.Fatal(err)
	}
	ended := "The question ended.\n\nquestion"
	if err := s.edit(context.Background(), wire.ChannelEditParams{MessageID: res.MessageID, Text: ended}); err != nil {
		t.Fatal(err)
	}
	ups := feishu.updates()
	if len(ups) != 1 || ups[0].method != http.MethodPatch {
		t.Fatalf("want one card PATCH, got %+v", ups)
	}
	if !strings.Contains(ups[0].content, "question") {
		t.Fatalf("ended card must keep the original question body: %s", ups[0].content)
	}
	if strings.Contains(ups[0].content, `"tag":"button"`) {
		t.Fatalf("ended card must not keep buttons: %s", ups[0].content)
	}
}

// A finished question without host text says so, instead of claiming that the press failed.
func TestOverWithoutTextSaysTheQuestionEnded(t *testing.T) {
	host := &pressHost{result: wire.ChannelPressResult{Status: wire.ChannelPressStatusOver}}
	s := buildService(t, newFeishuFake(t), newFakeRecords(), host)
	data, err := s.handlePayload(context.Background(), cardEvent(
		map[string]any{"token": "t", "action": "allow"}, testOwnerOpenID, "om_card"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), s.message("card_ended")) || strings.Contains(string(data), s.message("press_failed")) {
		t.Fatalf("unexpected answer for a finished question: %s", data)
	}
}

func TestFirstAskCardRefusalIsNoButtons(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.failCardSend = true
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	p := askParams("ref-nobuttons")
	_, err := s.send(context.Background(), p)
	var pe *ext.Error
	if !errors.As(err, &pe) || pe.Code != wire.ChannelErrorCodeNoButtons {
		t.Fatalf("want no_buttons error, got %v", err)
	}
}

func TestUnknownCardFailureIsNotNoButtons(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.setMode("500")
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	_, err := s.send(context.Background(), askParams("ref-unknown-card"))
	if err == nil {
		t.Fatal("expected error")
	}
	var pe *ext.Error
	if errors.As(err, &pe) && pe.Code == wire.ChannelErrorCodeNoButtons {
		t.Fatalf("unknown outcome must not be no_buttons: %v", err)
	}
}

func TestPartialSuccessNotNoButtons(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.failImageSend = true
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	p := askParams("ref-partial")
	p.Images = []wire.ChannelBlob{{Mime: "image/jpeg", Data: b64([]byte("x"))}}
	_, err := s.send(context.Background(), p)
	var pe *ext.Error
	if errors.As(err, &pe) && pe.Code == wire.ChannelErrorCodeNoButtons {
		t.Fatalf("later segment failure after card sent must not be no_buttons: %v", err)
	}
}

func askParams(ref string) wire.ChannelSendParams {
	p := sendParams(ref, "question", "")
	p.Kind = "ask"
	p.Ask = &wire.ChannelAsk{Token: "tok", Actions: []wire.MessagingAction{{ID: "ok", Title: "OK"}}}
	return p
}

func TestRestartResumesOnlyPendingSegments(t *testing.T) {
	for _, state := range []string{segPending, segSending, segUnknown} {
		t.Run(state, func(t *testing.T) {
			feishu := newFeishuFake(t)
			recs := newFakeRecords()
			s := buildService(t, feishu, recs, &fakeHost{})
			p := sendParams("ref-restart", "body", "")
			plans, err := s.planSegments(p)
			if err != nil {
				t.Fatal(err)
			}
			segs := newSegmentDocs(plans)
			for i := range segs {
				segs[i].State = state
			}
			doc := &receiptDoc{Ref: p.Ref, Fingerprint: fingerprintOfOrFail(t, p), Segments: segs, At: time.Now()}
			recs.seed(receiptCollection, receiptKeyOf(p.Ref), mustJSON(doc))

			// A new process shares the durable records but has empty in-memory locks.
			s2 := buildService(t, feishu, recs, &fakeHost{})
			_, err = s2.send(context.Background(), p)
			if state == segPending {
				if err != nil {
					t.Fatalf("pending segment should resume: %v", err)
				}
				if sends, _, _, _, _ := feishu.counts(); sends != 1 {
					t.Fatalf("sends = %d, want 1", sends)
				}
			} else {
				if err == nil {
					t.Fatalf("%s must block resend after restart", state)
				}
				if sends, _, _, _, _ := feishu.counts(); sends != 0 {
					t.Fatalf("sends = %d, want 0 for %s", sends, state)
				}
			}
		})
	}
}

func TestEditWithoutIndexFailsClosed(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})
	// A durable receipt exists but no message-id index (index is now written in the same transaction).
	doc := &receiptDoc{
		Ref: "ref-old", Fingerprint: "fp", State: segSent,
		Segments: []segmentDoc{{Index: 0, Kind: "card", UUID: "u", State: segSent, MessageID: "om_old_card"}},
	}
	recs.seed(receiptCollection, receiptKeyOf("ref-old"), mustJSON(doc))

	if err := s.edit(context.Background(), wire.ChannelEditParams{MessageID: "om_old_card", Text: "done"}); err == nil {
		t.Fatal("missing index must fail rather than scan or default to text")
	}
	if ups := feishu.updates(); len(ups) != 0 {
		t.Fatalf("no update call allowed without kind, got %d", len(ups))
	}
}

// TestReplyDoesNotNeedMessageReadPermission covers an app granted send scopes only. Replying to a
// normal message and to a topic message must both succeed without GET /im/v1/messages/:id, and the
// reply body must not carry reply_in_thread: Feishu keeps a reply in an existing topic by default
// (documented behavior, not verified against the real platform).
func TestReplyDoesNotNeedMessageReadPermission(t *testing.T) {
	feishu := newFeishuFake(t)
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})

	for _, anchor := range []string{"om_plain", "om_topic"} {
		if _, err := s.send(context.Background(), sendParams("ref-reply-"+anchor, "answer", anchor)); err != nil {
			t.Fatalf("reply to %s must not depend on message-read permission: %v", anchor, err)
		}
	}

	if len(feishu.replyCalls) != 2 {
		t.Fatalf("reply calls = %d, want 2 (normal and topic anchor)", len(feishu.replyCalls))
	}
	for i, call := range feishu.replyCalls {
		if _, sent := call.body["reply_in_thread"]; sent {
			t.Fatalf("reply %d must omit reply_in_thread so the platform default applies: %+v", i, call.body)
		}
	}
	if reads := feishu.messageReadCalls(); reads != 0 {
		t.Fatalf("message-read calls = %d, want 0 during every reply", reads)
	}
}

func fingerprintOfOrFail(t *testing.T, p wire.ChannelSendParams) string {
	t.Helper()
	fp, err := fingerprintOf(p)
	if err != nil {
		t.Fatal(err)
	}
	return fp
}

func TestCompletedRefReplayMakesNoPlatformRequest(t *testing.T) {
	feishu := newFeishuFake(t)
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	p := sendParams("ref-replay-done", "body", "om_topic")
	if _, err := s.send(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	sends, replies, _, _, _ := feishu.counts()
	if sends != 0 || replies != 1 {
		t.Fatalf("first reply counts send=%d reply=%d", sends, replies)
	}
	if _, err := s.send(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	sends2, replies2, _, _, _ := feishu.counts()
	if sends2 != 0 || replies2 != 1 {
		t.Fatalf("replay made new requests send=%d reply=%d", sends2, replies2)
	}
	if reads := feishu.messageReadCalls(); reads != 0 {
		t.Fatalf("message-read calls = %d, want 0 on both first send and replay", reads)
	}
}
