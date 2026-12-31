//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Idle acceptance preserves the handoff for exactly one subsequent message (#14488).
func TestConversationSwitchIdleItemKeepsTheHandoffForTheNextMessage(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	started := r.postSwitch(t, `{"conversation_ids":["fresh-chat"],"launcher":"fallback","model":"new-model"}`)
	conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": convswitch.Switched})
	checkNextHandoff(t, r)
}

func TestConversationSwitchFeishuIdleWithoutBody(t *testing.T) {
	r, ctx := newConversationSwitchTestRig(t), t.Context()
	putLaunchers(t, r.s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gateway", Agent: "codex", BaseURL: "https://gateway.example/v1", Model: "gpt"}})
	q := assistantwire.ChatModelSwitchReq{Target: botTarget{Kind: targetPersona, MachineID: "server", SessionID: "fresh-chat"}, MessageID: "idle", Patch: assistantwire.ChatModelPatch{Runtime: "codex", Channel: "gateway", Model: "gpt"}}
	book := r.s.convswitch()
	if got, err := book.ChatSwitch(ctx, q); err != nil || got.Outcome != assistantwire.ChatSwitching {
		t.Fatal(got, err)
	}
	state, _, err := book.Load(ctx)
	if err != nil || len(state.Batches) != 1 {
		t.Fatal(state, err)
	}
	conversationSwitchTestDrive(t, r.s, state.Batches[0].ID, map[string]string{"fresh-chat": convswitch.Switched})
	q.MessageID, q.Patch, q.Reset = "reset-idle", assistantwire.ChatModelPatch{}, true
	if got, err := book.ChatSwitch(ctx, q); err != nil || got.Outcome != assistantwire.ChatSwitched {
		t.Fatal(got, err)
	}
	checkNextHandoff(t, r)
}

func checkNextHandoff(t *testing.T, r *conversationSwitchTestRig) {
	t.Helper()
	ctx := t.Context()
	to := func(id string) []map[string]any {
		var out []map[string]any
		for _, call := range conversationSwitchTestAllCalls(r) {
			var p map[string]any
			if call.Method == DeviceSessionSend && json.Unmarshal(call.Params, &p) == nil && p["session_id"] == id {
				out = append(out, p)
			}
		}
		return out
	}
	if got := to("prepared-chat-1"); len(got) != 0 {
		t.Fatalf("unexpected delivery: %+v", got)
	}
	for i, text := range []string{"the owner's next message", "and one more"} {
		id := fmt.Sprintf("owner-%d", i+1)
		if err := r.s.call(ctx, "server", DeviceSessionSend, map[string]any{"session_id": "fresh-chat", "text": text, "client_msg_id": id}, nil); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "message on the target", func() bool {
			r.s.logicalHistory().LogicalSweep(ctx)
			return len(to("prepared-chat-1")) == i+1
		})
		sent := to("prepared-chat-1")[i]
		body := fmt.Sprint(sent["text"])
		if sent["client_msg_id"] != id || !strings.Contains(body, text) || strings.Contains(body, "<persona-context") != (i == 0) {
			t.Fatalf("handoff for %s: %+v", id, sent)
		}
	}
	if got := to("fresh-chat"); len(got) != 0 {
		t.Fatalf("a message reached the retired source: %+v", got)
	}
}

func TestConversationSwitchFeishuHandoff(t *testing.T) {
	needsLarkLayer(t)
	r, ctx := newConversationSwitchTestRig(t), t.Context()
	s, f := r.s, r.f
	var ahead atomic.Int64 // how far the channels' clock is past the real one
	s.setChannelTestClock(func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) })
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "gateway", Agent: "codex", BaseURL: "https://gateway.example/v1", Model: "gpt"}})
	h := larkHost{channelData: channelData{s: s}}
	target := botTarget{Kind: targetPersona, MachineID: "server", SessionID: "fresh-chat"}
	q := assistantwire.ChatModelSwitchReq{Target: target, MessageID: "change", Patch: assistantwire.ChatModelPatch{Runtime: "codex", Channel: "gateway", Model: "gpt"}}
	busy := q
	busy.MessageID, busy.Target.SessionID = "later", "busy-chat"
	if got, err := h.SwitchSessionModel(ctx, busy); err != nil || got.Outcome != assistantwire.ChatQueued {
		t.Fatalf("busy: %+v %v", got, err)
	}
	for range 2 {
		if got, err := h.SwitchSessionModel(ctx, q); err != nil || got.Outcome != assistantwire.ChatSwitching {
			t.Fatalf("idle: %+v %v", got, err)
		}
	}
	state, _, err := s.convswitch().Load(ctx)
	if err != nil || len(state.Batches) != 2 || state.Batches[1].Items[0].OperationID != "fb_sw_change" {
		t.Fatalf("replay: %+v %v", state, err)
	}
	f.answerNodeLoopback(DeviceSessionSendOnce, func(_ string, raw json.RawMessage) (any, error) {
		_, _, err := s.logicalCall(ctx, "server", DeviceSessionSend, raw)
		return nil, err
	})
	rt, err := h.ResolveTarget(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.StartRun(ctx, rt, target, "question", "question text", nil, "", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if pending, err := r.d.ConversationInputPending(ctx, "server", "fresh-chat"); err != nil || !pending {
		t.Fatal("input not queued", err)
	}
	conversationSwitchTestDrive(t, s, state.Batches[1].ID, map[string]string{"fresh-chat": convswitch.Switched})
	sent := conversationSwitchTestOperationCallsFor(r, "question text")
	if len(sent) != 1 || !strings.Contains(string(sent[0].Params), "prepared-chat-1") || !strings.Contains(string(sent[0].Params), "persona-context") {
		t.Fatalf("delivery %+v", sent)
	}
	msg := channel.ClientMsgID(channel.Feishu, "question")
	history := historyRuntime{history: "new", items: []proto.Item{{ID: "u", Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: msg, Text: "question text"}, {ID: "a", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "answer text"}}}
	f.answerNode(DeviceSessionItems, history.page)
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) { return map[string]string{"message_id": "posted"}, nil })
	ahead.Store(int64(channel.QuietGrace)) // a turn never seen working is read only after it
	waitFor(t, "Feishu answer", func() bool {
		s.checkChannelRun("fb_question")
		for _, post := range f.appParams(AppFeishu, FeishuPost) {
			if post["reply_to"] == "question" && strings.Contains(fmt.Sprint(post), "answer text") {
				return true
			}
		}
		return false
	})
	q.MessageID, q.Patch, q.Reset = "reset", assistantwire.ChatModelPatch{}, true
	if got, err := h.SwitchSessionModel(ctx, q); err != nil || got.Outcome != assistantwire.ChatSwitched {
		t.Fatalf("reset %+v %v", got, err)
	}
	if p, ok := s.models().ModelPickOf(ctx, "server", "fresh-chat"); !ok || p.Launcher != "gateway" || p.Model != "" || p.Effort != "" {
		t.Fatalf("segment reset: %+v %v", p, ok)
	}
}
