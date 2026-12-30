package bot

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/sdk/go/wire"
	"strings"
	"testing"
)

type managedHost struct {
	*fakeRecords
	*pressHost
	received []wire.ChannelMessage
}

func (h *managedHost) ChannelReceive(_ context.Context, _ string, m wire.ChannelMessage) error {
	h.received = append(h.received, m)
	return nil
}
func TestCurrentPairAndGeneration(t *testing.T) {
	ctx := t.Context()
	h := &managedHost{fakeRecords: newFakeRecords(), pressHost: &pressHost{}}
	p := policy{App: testAppID, Owner: testOwnerOpenID, Pair: "first", Chat: "oc_dm", Generation: 2, Groups: map[string]bool{"oc_group_1": true}, Visitors: map[string]bool{"oc_group_1": true}}
	save := func() { raw, _ := json.Marshal(p); h.seed("chat", "bot/policy", raw) }
	start := func() (*Service, error) { return New(ctx, testAppID, "feishu", &fakePlatform{bot: testBotOpenID}, h) }
	if _, err := start(); err == nil {
		t.Fatal("started without policy")
	}
	save()
	s, err := start()
	if err != nil {
		t.Fatal(err)
	}
	ownerGroup := messageEnvelope(strings.ReplaceAll(groupNoMention, "ou_guest_9", testOwnerOpenID))
	receive := func(data []byte, count int, retry bool) {
		t.Helper()
		_, err := s.handlePayload(ctx, data)
		if (err != nil) != retry || len(h.received) != count {
			t.Fatalf("received %d, want %d, retry=%v: %v", len(h.received), count, retry, err)
		}
	}
	receive(ownerGroup, 0, false)
	p.Groups["oc_group_1"] = false
	save()
	receive(ownerGroup, 1, false)
	receive(messageEnvelope(groupNoMention), 1, false)
	receive(messageEnvelope(guestGroupMention), 2, false)
	receive(messageEnvelope(guestGroupMention), 3, false)
	src, err := s.visitor(ctx, "om_guest_1")
	if err != nil || src.Chat != "oc_group_1" || src.Sender != "ou_guest_9" {
		t.Fatal(src, err)
	}
	doc := &receiptDoc{MessageID: "om_card", Generation: 2, Pair: p.Pair, CardText: "allow?"}
	if err := s.commitReceiptAndIndex(ctx, receiptKeyOf("ask"), 0, doc, "om_card"); err != nil {
		t.Fatal(err)
	}
	press := cardEvent(map[string]any{"token": "tok", "action": "allow"}, testOwnerOpenID, "om_card")
	receive(press, 3, false)
	if len(h.calls) != 1 {
		t.Fatal(h.calls)
	}
	p.Pair = "next"
	save()
	receive(press, 3, false)
	if len(h.calls) != 1 {
		t.Fatal("old pair pressed")
	}
	for _, id := range []string{"om_guest_1", "om_elsewhere", ""} {
		if _, err := s.send(ctx, wire.ChannelSendParams{Ref: "bg:one", ReplyTo: id, Text: "answer"}); err == nil {
			t.Fatal("detached visitor reply", id)
		}
	}
	p.Owner = ""
	save()
	receive(messageEnvelope(ownerDM), 3, false)
	p.Generation++
	save()
	receive(messageEnvelope(ownerDM), 3, true)
	receive(press, 3, true)
	h.seed("chat", "bot/policy", []byte("bad"))
	receive(press, 3, true)
	receive(messageEnvelope(ownerDM), 3, true)
}
