package channelpace_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func installedChat() channel.View {
	return channel.View{ID: buttonChat, Plugin: "example", Source: channel.SourcePlugin, Kind: channel.KindIM,
		Installed: true, Enabled: true, State: channel.StateConnected,
		Capabilities: channel.Capabilities{Progress: true, Asks: channel.AsksButtons, MaxText: 128}}
}

type boardChat struct {
	unavailablePluginReceiveBook
	view channel.View
	chat *pressChat
}

func (b *boardChat) PluginView(context.Context, string) (channel.View, bool, error) {
	return b.view, b.view.ID != "", nil
}
func (b *boardChat) Waiting(id string) channel.Waiting {
	return channelpace.WaitingFor([]*channel.Run{{Channel: buttonChat}, {Channel: "other"}, {Channel: buttonChat, ReceiptPending: true}}, b.chat.asks, id)
}

type globalOverview struct{ botcard.CommandData }

func (globalOverview) TasksOverview(context.Context) ([]*botcard.Card, []string) {
	return nil, []string{"Unrelated private input"}
}

func TestInstalledChannelBoard(t *testing.T) {
	chat := newPressChat(permission("question"))
	b := &boardChat{view: installedChat(), chat: chat}
	chat.ask(t)
	chat.asks = append(chat.asks, &channel.Ask{Channel: "other"}, &channel.Ask{Channel: buttonChat, AwayAt: chat.now})
	yes := true
	request := channel.Message{ID: "request", Text: "/tasks", Owner: &yes, ChatKind: channel.ChatKindDirect}
	read := func() string {
		t.Helper()
		var reply string
		hooks := channelpace.NewReceiveHooks(true, nil, func(text string) { reply = text }, nil, nil, nil)
		_, handled, err := channelpace.Receive(t.Context(), b, globalOverview{}, channelpace.NewBinding(buttonChat, "", 1, 1, 0), request, "act", hooks)
		if err != nil || !handled {
			t.Fatalf("handled=%v err=%v", handled, err)
		}
		return reply
	}
	want(t, "waiting", read(), "Waiting on 1 answer\n1 question waiting for your reply")
	request.Text = "/status"
	want(t, "private status", read(), "Messages go to: Main chat\nWaiting on 1 answer\n1 question waiting for your reply")
	request.ChatKind = channel.ChatKindGroup
	want(t, "shared status", read(), "Messages go to: Main chat")
	request.Text, request.ChatKind = "/tasks", channel.ChatKindDirect
	want(t, "press", chat.press(t, 0, "allow", false), "answered")
	want(t, "stale press", chat.press(t, 0, "allow", false), "over")
	want(t, "completion", len(chat.edits), 1)
	want(t, "after answer", read(), "Waiting on 1 answer\n0 questions waiting for your reply")
	for _, kind := range []channel.ChatKind{channel.ChatKindGroup, channel.ChatKindTopic} {
		request.ChatKind = kind
		want(t, "shared chat", read(), i18n.T(i18n.En, "http-status.unavailable"))
	}
	request.ChatKind = channel.ChatKindDirect
	b.view.Kind = channel.KindMention
	want(t, "mention", read(), i18n.T(i18n.En, "http-status.unavailable"))
	b.view = installedChat()
	b.view.State, b.view.Enabled = channel.StateDisabled, false
	want(t, "disabled", read(), "")
}

type updateBook struct {
	receiptBook
	view channel.View
}

func (b *updateBook) PluginView(context.Context, string) (channel.View, bool, error) {
	return b.view, b.view.ID != "", nil
}

func TestInstalledChannelProgressSettlement(t *testing.T) {
	ctx := t.Context()
	b := &updateBook{view: installedChat()}
	b.open = true
	run := channel.Run{ID: "run", Channel: buttonChat, SessionID: "parent", ReplyTo: "request", Ext: map[string]string{"chat_kind": "direct"}}
	var edits []string
	var sends, settlements int
	call := func(_ context.Context, method string, params, out any) error {
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		var frame map[string]any
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if frame["channel"] != buttonChat || strings.Contains(string(raw), "parent") {
			t.Fatalf("unscoped frame %s", raw)
		}
		switch method {
		case assistantwire.ChannelsSend:
			if frame["reply_to"] != "request" {
				t.Fatalf("lost anchor %s", raw)
			}
			if frame["kind"] == channel.OutNote {
				out.(*channel.SendResult).MessageID = "card"
				return nil
			}
			if frame["work_pending"] != true || frame["text"] != "Started." || frame["ref"] != "run:0" {
				t.Fatalf("answer %s", raw)
			}
			sends++
			out.(*channel.SendResult).WorkReceipt = "opaque"
		case assistantwire.ChannelsEdit:
			if frame["message_id"] == "card" {
				edits = append(edits, frame["text"].(string))
				return nil
			}
			if len(frame) != 2 || frame["work_receipt"] != "opaque" {
				t.Fatalf("settle %s", raw)
			}
			settlements++
			if settlements == 1 {
				return errors.New("offline")
			}
		default:
			t.Fatal(method)
		}
		return nil
	}
	progress := func() channelpace.Progress { return channelpace.NewProgress(b.view, run, i18n.En, call, t.Logf) }
	run.Ext["card"] = progress().Show(ctx, time.Minute, nil, "Working")
	progress().Show(ctx, 2*time.Minute, nil, "Checking")
	err := channelpace.AnswerSink(ctx, buttonChat, &run, "Started.", "", 3*time.Minute, false, run.Ext, progress(),
		func(ctx context.Context, reply channel.SendParams, _ string, card proto.ToneCardRef, into func(map[string]any) bool) error {
			return channelpace.SendPieces(ctx, b, call, buttonChat, reply, run.SessionID, card, nil, nil, into)
		}, t.Logf)
	if err != nil || sends != 1 || len(edits) != 2 || !strings.Contains(edits[0], "Checking") || !strings.HasPrefix(edits[1], "Finished") || len(b.receipts) != 1 {
		t.Fatalf("answer err=%v sends=%d edits=%q receipts=%d", err, sends, edits, len(b.receipts))
	}
	channelpace.SettleWork(ctx, b, call)
	raw, err := json.Marshal(b.receipts)
	if err != nil {
		t.Fatal(err)
	}
	b = &updateBook{view: installedChat()}
	if err := json.Unmarshal(raw, &b.receipts); err != nil {
		t.Fatal(err)
	}
	b.view.Enabled, b.view.State = false, channel.StateDisabled
	channelpace.SettleWork(ctx, b, call)
	b.view = installedChat()
	b.view.Plugin = "replacement"
	channelpace.SettleWork(ctx, b, call)
	want(t, "settlements while pending, disabled or replaced", settlements, 0)
	b.view = installedChat()
	for range 3 {
		channelpace.SettleWork(ctx, b, call)
	}
	want(t, "settlement with one retry", settlements, 2)
	want(t, "outstanding", len(b.receipts), 0)
	want(t, "answer sends", sends, 1)
}

func TestInstalledChannelProgressRechecksScope(t *testing.T) {
	for _, name := range []string{"disabled", "uninstalled", "other channel", "shared", "capability removed", "mention"} {
		t.Run(name, func(t *testing.T) {
			v := installedChat()
			run := channel.Run{Channel: buttonChat, Ext: map[string]string{"chat_kind": "direct", "card": "saved"}}
			switch name {
			case "disabled":
				v.State, v.Enabled = channel.StateDisabled, false
			case "uninstalled":
				v.Installed = false
			case "other channel":
				v.ID = "other"
			case "shared":
				run.Ext["public"] = "1"
			case "capability removed":
				v.Capabilities.Progress = false
			case "mention":
				v.Kind = channel.KindMention
			}
			call := func(context.Context, string, any, any) error { t.Fatal("unexpected progress callback"); return nil }
			p := channelpace.NewProgress(v, run, i18n.En, call, t.Logf)
			p.Show(t.Context(), time.Minute, nil, "Private draft")
			p.End(t.Context(), time.Minute)
			if p.Into(t.Context(), "ref", 0)(map[string]any{"ref": "ref", "text": "Answer"}) {
				t.Fatal("answer consumed by a stale card")
			}
		})
	}
}

type switchableChat struct {
	*pressChat
	view channel.View
}

func (c *switchableChat) TextChannels(ctx context.Context) []channel.View {
	return channelpace.ConnectedIM([]channel.View{c.view}, func(v channel.View) channel.View {
		v.Features = c.pressChat.TextChannels(ctx)[0].Features
		return v
	})
}

func TestInstalledChannelDisabledLeavesDecisionInCore(t *testing.T) {
	ctx := t.Context()
	c := &switchableChat{pressChat: newPressChat(permission("pending")), view: installedChat()}
	c.view.State, c.view.Enabled = channel.StateDisabled, false
	channelpace.InteractionFanout(ctx, c, c.up[0])
	pending, err := c.PendingCards(ctx)
	if err != nil || len(pending) != 1 || c.sent != 0 {
		t.Fatalf("pending=%d err=%v sends=%d", len(pending), err, c.sent)
	}
	// The regular panel still resolves the same occurrence through Core.
	allow := true
	result, err := c.ResolveAt(ctx, "", pending[0].ID, proto.Resolution{Approve: &allow}, "", &pending[0].CreatedAt)
	if err != nil || !result.OK || len(c.up) != 0 || len(c.edits) != 0 {
		t.Fatalf("resolution=%v err=%v pending=%d edits=%d", result, err, len(c.up), len(c.edits))
	}
}
