//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	_ "github.com/nwverse/persona/server/internal/modules/all" // link the built-in channel and task modules
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	machine, session = "server", "s1"
	mixedWords       = "The app deploy is done, and all three machines are healthy."
)

// conversationHub is one idle conversation: its transcript, what the channel was sent, and what was asked of it.
type conversationHub struct {
	mu    sync.Mutex
	items []proto.Item
	sent  map[string][]string // reply_to -> texts
	asks  []map[string]any
	cards []string // the progress cards of the built-in channel, as last written

	sending func(n int) error // runs as the nth ask is sent, before it lands; nil: it lands at once
	tries   int
}

func (*conversationHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistant.Placement{MachineID: machine}}, nil
}

func (h *conversationHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if call.Method == assistantwire.DeviceSessionSendOnce && h.sending != nil {
		h.tries++
		n := h.tries
		h.mu.Unlock()
		err := h.sending(n)
		h.mu.Lock()
		if err != nil {
			return nil, err
		}
	}
	var p map[string]any
	_ = json.Unmarshal(call.Params, &p)
	switch call.Method {
	case assistantwire.DeviceSessionGet:
		return json.Marshal(map[string]any{"ok": true, "session": proto.Session{SessionID: session, MachineID: machine, Assistant: true}})
	case assistantwire.DeviceSessionItems:
		after, _ := p["after_seq"].(float64)
		return json.Marshal(map[string]any{"items": h.items[min(int(after), len(h.items)):], "to_seq": len(h.items)})
	case assistantwire.DeviceSessionSendOnce:
		h.asks = append(h.asks, p)
	}
	return json.RawMessage(`{}`), nil
}

func (h *conversationHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsList:
		return json.Marshal(map[string]any{"channels": []channel.View{{ID: channel.Feishu, Kind: channel.KindIM, Source: channel.SourceBuiltin, Installed: true}, {ID: "examplechat", Name: "Example Chat", Kind: channel.KindIM,
			Source: channel.SourcePlugin, Installed: true, State: channel.StateConnected, Capabilities: channel.Capabilities{MaxText: 4000, Threads: true}}}})
	case call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsSend:
		var p struct {
			ReplyTo string `json:"reply_to"`
			Text    string `json:"text"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.sent[p.ReplyTo] = append(h.sent[p.ReplyTo], p.Text)
	case call.AppID == assistant.AppFeishu && call.Method == assistantwire.FeishuStatusGet:
		return json.Marshal(assistantwire.FeishuStatus{Ready: true, Features: assistantwire.FeishuFeatures{Cards: true}})
	case call.AppID == assistant.AppFeishu && (call.Method == assistantwire.FeishuPost || call.Method == assistantwire.FeishuUpdateCard):
		h.cards = append(h.cards, string(call.Params))
		return json.RawMessage(`{"message_id":"om_1"}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (*conversationHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*conversationHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*conversationHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*conversationHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*conversationHub) Tell(string, any) error                                   { return nil }
func (*conversationHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (h *conversationHub) add(items ...proto.Item) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, it := range items {
		it.Seq = len(h.items) + 1
		it.ID = fmt.Sprint("i", it.Seq)
		h.items = append(h.items, it)
	}
}

func (h *conversationHub) seen() (asks []map[string]any, sent map[string][]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	sent = map[string][]string{}
	for to, texts := range h.sent {
		sent[to] = append([]string(nil), texts...)
	}
	return append([]map[string]any(nil), h.asks...), sent
}

// waiting starts a service that waits on each message ("<chat>/<id>") in a direct chat where every message has its own
// reply scope, as a restart restores the runs.
func waiting(t *testing.T, messages ...string) (*assistant.Service, *conversationHub) {
	t.Helper()
	h := &conversationHub{sent: map[string][]string{}}
	return waitingOn(t, h, messages...), h
}

// waitingOn is waiting on a hub made by the test.
func waitingOn(t *testing.T, h *conversationHub, messages ...string) *assistant.Service {
	t.Helper()
	var runs []*channel.Run
	for _, m := range messages {
		chat, id, _ := strings.Cut(m, "/")
		runs = append(runs, &channel.Run{ID: "examplechat_" + id, Channel: "examplechat", MachineID: machine, SessionID: session, ReplyTo: id,
			MsgIDs: []string{"examplechat-" + id}, Started: time.Now().Add(-time.Minute), Seen: true,
			Ext: map[string]string{"chat_id": chat, "chat_kind": "direct", "reply_scope": "message:" + id}})
	}
	return following(t, h, runs)
}

// following starts a service that takes runs up again.
func following(t *testing.T, h *conversationHub, runs []*channel.Run) *assistant.Service {
	t.Helper()
	return followingOn(t, h, runs)
}

func followingOn(t *testing.T, h assistant.Hub, runs []*channel.Run) *assistant.Service {
	t.Helper()
	anchors := channelroute.Anchors{}.With(machine, session, assistantwire.ChannelAnchor{Contribution: "examplechat", ReplyTo: runs[0].ReplyTo, Sequence: 1})
	raw, err := json.Marshal(map[string]any{"runs": runs, "channel_anchor": anchors})
	if err != nil {
		t.Fatal(err)
	}
	store := &platformtest.ChannelStore{}
	store.SetRaw("channels.state", raw)
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	t.Cleanup(s.Close)
	go s.Run(t.Context()) // its sweep takes the restored runs up again
	return s
}

// ended reports the turn's end until the channel shows what cond wants.
func ended(t *testing.T, s *assistant.Service, h *conversationHub, cond func(asks []map[string]any, sent map[string][]string) bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; {
		s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: machine, SessionID: session})
		for range 20 {
			if cond(h.seen()) {
				return
			}
			select {
			case <-t.Context().Done():
			case <-time.After(10 * time.Millisecond):
			}
		}
		if time.Now().After(deadline) {
			asks, sent := h.seen()
			t.Fatalf("still waiting; asked %d times, sent %v", len(asks), sent)
		}
	}
}

// eventually looks every few milliseconds until cond holds, and reports whether it did within d.
func eventually(t *testing.T, d time.Duration, cond func() bool) bool {
	t.Helper()
	tick, end := time.NewTicker(10*time.Millisecond), time.After(d)
	defer tick.Stop()
	for !cond() {
		select {
		case <-tick.C:
		case <-end:
			return cond()
		}
	}
	return true
}

func asked(n int) func([]map[string]any, map[string][]string) bool {
	return func(asks []map[string]any, _ map[string][]string) bool { return len(asks) >= n }
}

func answered(ids ...string) func([]map[string]any, map[string][]string) bool {
	return func(_ []map[string]any, sent map[string][]string) bool {
		for _, id := range ids {
			if len(sent[id]) == 0 {
				return false
			}
		}
		return true
	}
}

func input(id, text string) proto.Item {
	return proto.Item{Role: "user", Kind: proto.KindText, Text: text, ClientMsgID: id}
}

func absorbed(id, text string) proto.Item {
	it := input(id, text)
	it.Queued = true
	return it
}

func says(text string) proto.Item {
	return proto.Item{Role: "assistant", Kind: proto.KindText, Text: text}
}

var (
	toolUse    = proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "tu1", ToolName: "Bash"}
	toolResult = proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "tu1", Text: "ok"}
	compacted  = proto.Item{Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice, Compact: &proto.Compact{Trigger: "auto"}}
)

// #41287, and #31323 with a message from the app: neither the turn's mixed words nor the passing line before them go
// out. The chat is asked for its own answer and gets it.
func TestSharedTurnAsksForTheChatsOwnAnswer(t *testing.T) {
	t.Parallel()
	s, h := waiting(t, "a/a1")
	h.add(input("examplechat-a1", "How are the machines?"), says("Checking."), toolUse, toolResult, absorbed("app-7", "deploy the app"), compacted, says(mixedWords))
	ended(t, s, h, asked(1))
	asks, sent := h.seen()
	text, _ := asks[0]["text"].(string)
	if len(sent) != 0 || !strings.Contains(text, "How are the machines?") || strings.Contains(text, "deploy the app") {
		t.Fatalf("sent %v, asked %q", sent, text)
	}
	h.add(input(asks[0]["client_msg_id"].(string), text), says("All healthy."))
	ended(t, s, h, answered("a1"))
	if _, sent := h.seen(); len(sent["a1"]) != 1 || sent["a1"][0] != "All healthy." {
		t.Fatalf("sent %v", sent)
	}
}

// The turn that should answer is shared again: one neutral line, no second ask.
func TestSharedAgainSendsANeutralLine(t *testing.T) {
	t.Parallel()
	s, h := waiting(t, "a/a1")
	h.add(input("examplechat-a1", "How are the machines?"), toolUse, toolResult, absorbed("app-7", "deploy the app"), says(mixedWords))
	ended(t, s, h, asked(1))
	asks, _ := h.seen()
	h.add(input(asks[0]["client_msg_id"].(string), "again"), toolUse, toolResult, absorbed("app-8", "and the docs?"), says("Docs are out. "+mixedWords))
	ended(t, s, h, answered("a1"))
	asks, sent := h.seen()
	if len(asks) != 1 || len(sent["a1"]) != 1 || sent["a1"][0] != i18n.T("en", "assistant-channels_runs.mixed_unanswered") {
		t.Fatalf("asked %d times, sent %v", len(asks), sent)
	}
}

// The report's case, and the same without the app message: two chats with two requests each in one turn. Each request
// gets its own answer, asked for one after another so that the asks do not share a turn either.
func TestTwoChatsInOneTurnNeverShareAnAnswer(t *testing.T) {
	t.Parallel()
	for name, extra := range map[string][]proto.Item{"with an app message": {absorbed("app-7", "deploy the app")}, "without one": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, h := waiting(t, "a/a1", "b/b1", "a/a2", "b/b2")
			h.add(input("examplechat-a1", "request a1"), toolUse, toolResult, absorbed("examplechat-b1", "request b1"),
				absorbed("examplechat-a2", "request a2"), absorbed("examplechat-b2", "request b2"))
			h.add(append(extra, says(mixedWords))...)
			for turn := range 4 {
				ended(t, s, h, asked(turn+1))
				asks, _ := h.seen()
				if len(asks) != turn+1 {
					t.Fatalf("%d asks at once", len(asks)-turn)
				}
				id, _ := asks[turn]["client_msg_id"].(string)
				h.add(input(id, "again"), says("answer to "+id))
			}
			ended(t, s, h, answered("a1", "a2", "b1", "b2"))
			_, sent := h.seen()
			for _, id := range []string{"a1", "a2", "b1", "b2"} {
				if want := "answer to examplechat-examplechat_" + id + "-again"; len(sent[id]) != 1 || sent[id][0] != want {
					t.Fatalf("%s got %q, want %q", id, sent[id], want)
				}
			}
		})
	}
}

// Follow-ups in one chat, with a supervision digest between them, keep getting the turn's last words with no extra ask.
func TestFollowUpsInOneChatGetTheTurnsLastWords(t *testing.T) {
	t.Parallel()
	s, h := waiting(t, "a/a1", "a/a2")
	digest := absorbed("supervise-3", "digest")
	digest.Source = &proto.MessageSource{Kind: proto.SourceSupervision}
	h.add(input("examplechat-a1", "machines?"), says("Checking."), toolUse, toolResult, absorbed("examplechat-a2", "and the disks?"), digest, says("Both are healthy."))
	ended(t, s, h, answered("a1", "a2"))
	asks, sent := h.seen()
	if len(asks) != 0 || len(sent["a1"]) != 1 || len(sent["a2"]) != 1 || sent["a1"][0] != "Both are healthy." || sent["a2"][0] != "Both are healthy." {
		t.Fatalf("asked %d times, sent %v", len(asks), sent)
	}
}

// Both runs of a shared turn are checked while the first ask is still being sent, with or without words to hold back:
// one ask at a time, and each chat gets its own answer.
func TestAsksOfOneConversationNeverOverlap(t *testing.T) {
	t.Parallel()
	for name, last := range map[string][]proto.Item{"mixed words": {says(mixedWords)}, "no answer": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entered, release := make(chan int, 8), make(chan struct{})
			h := &conversationHub{sent: map[string][]string{}, sending: func(n int) error {
				entered <- n
				<-release
				return nil
			}}
			h.add(append([]proto.Item{input("examplechat-a1", "request a1"), toolUse, toolResult, absorbed("examplechat-b1", "request b1"), toolUse, toolResult}, last...)...)
			s := waitingOn(t, h, "a/a1", "b/b1")
			<-entered
			for range 4 { // the watch loop checks the other run too, every second
				go s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: machine, SessionID: session})
			}
			select {
			case <-entered:
				t.Error("a second ask was sent while the first was on its way")
			case <-time.After(3 * time.Second):
			}
			close(release)
			for turn := range 2 {
				ended(t, s, h, asked(turn+1))
				asks, _ := h.seen()
				if len(asks) != turn+1 {
					t.Fatalf("%d asks at once", len(asks)-turn)
				}
				id, _ := asks[turn]["client_msg_id"].(string)
				h.add(input(id, "again"), says("answer to "+id))
			}
			ended(t, s, h, answered("a1", "b1"))
			_, sent := h.seen()
			for _, id := range []string{"a1", "b1"} {
				if want := "answer to examplechat-examplechat_" + id + "-again"; len(sent[id]) != 1 || sent[id][0] != want {
					t.Fatalf("%s got %q, want %q", id, sent[id], want)
				}
			}
		})
	}
}

// An ask that cannot be sent ends its own run with the neutral line and lets the next run ask.
func TestAFailedAskLetsTheNextRunAsk(t *testing.T) {
	t.Parallel()
	h := &conversationHub{sent: map[string][]string{}, sending: func(n int) error {
		if n == 1 {
			return errors.New("offline")
		}
		return nil
	}}
	h.add(input("examplechat-a1", "request a1"), toolUse, toolResult, absorbed("examplechat-b1", "request b1"), says(mixedWords))
	s := waitingOn(t, h, "a/a1", "b/b1")
	ended(t, s, h, asked(1))
	asks, _ := h.seen()
	id, _ := asks[0]["client_msg_id"].(string)
	h.add(input(id, "again"), says("answer to "+id))
	ended(t, s, h, answered("a1", "b1"))
	_, sent := h.seen()
	neutral := i18n.T("en", "assistant-channels_runs.mixed_unanswered")
	got := []string{strings.Join(sent["a1"], "|"), strings.Join(sent["b1"], "|")}
	if want := "answer to " + id; !(got[0] == neutral && got[1] == want || got[1] == neutral && got[0] == want) {
		t.Fatalf("sent %v", sent)
	}
}

// A turn that took in the app's message ends without an answer. The turn that answers the ask is the run's own: its
// steps show on the progress card, after those from before the app's message.
func TestTheAskedTurnShowsItsSteps(t *testing.T) {
	skipWithoutLarkModule(t)
	t.Parallel()
	step := func(id, command string) []proto.Item {
		return []proto.Item{{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"` + command + `"}`)},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: "ok"}}
	}
	h := &conversationHub{sent: map[string][]string{}}
	h.add(input("feishu-a1", "How are the machines?"))
	h.add(step("tu1", "uptime")...)
	h.add(absorbed("app-7", "deploy the app"))
	h.add(step("tu2", "deploy-app")...)
	s := following(t, h, []*channel.Run{{ID: "feishu_a1", Channel: channel.Feishu, MachineID: machine, SessionID: session, ReplyTo: "a1",
		MsgIDs: []string{"feishu-a1"}, Started: time.Now().Add(-time.Minute), Seen: true}})
	shown := func(want string) func([]map[string]any, map[string][]string) bool {
		return func([]map[string]any, map[string][]string) bool { return strings.Contains(h.lastCard(), want) }
	}
	ended(t, s, h, shown("uptime"))
	ended(t, s, h, asked(1))
	asks, _ := h.seen()
	h.add(input(asks[0]["client_msg_id"].(string), "again"))
	h.add(step("tu3", "df -h")...)
	ended(t, s, h, shown("df -h"))
	if card := h.lastCard(); !strings.Contains(card, "uptime") || strings.Contains(card, "deploy-app") {
		t.Fatalf("the card shows %s", card)
	}
}

func (h *conversationHub) lastCard() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.cards) == 0 {
		return ""
	}
	return h.cards[len(h.cards)-1]
}
