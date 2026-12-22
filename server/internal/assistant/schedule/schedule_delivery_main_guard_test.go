package schedule

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

// deliveryGuardTestHost supplies only KnownMain; TaskDeliveryForConversation's main guard and
// LockedSchedule touch nothing else on the host.
type deliveryGuardTestHost struct {
	Host
	main  string
	known bool
}

func (h *deliveryGuardTestHost) KnownMain(context.Context) (string, bool) { return h.main, h.known }

func testFeishuThreadAnchor() *TaskDelivery {
	return &TaskDelivery{
		Channel:  channel.Feishu,
		ChatID:   assistantwire.FeishuChatID("oc_topic"),
		ThreadID: assistantwire.FeishuThreadID("omt_topic"),
	}
}

func TestGroupDeliveryFiltersPrivateTurnsInReusedConversation(t *testing.T) {
	group := &TaskDelivery{Channel: channel.Feishu, ChatID: "oc_group"}
	accept := DeliveryTurnFilter(group)
	run := proto.Item{Role: "user", Kind: proto.KindText, Text: "Check status", Source: &proto.MessageSource{Kind: proto.SourcePatrol}}
	owner := proto.Item{Role: "user", Kind: proto.KindText, Text: "Private follow-up", ClientMsgID: "app-message"}
	relay := proto.Item{Role: "user", Kind: proto.KindText, Text: "Relayed request", Source: &proto.MessageSource{Kind: proto.SourceConversation}}
	for _, items := range [][]proto.Item{nil, {owner}, {run, owner}, {relay}} {
		if accept(items) {
			t.Fatalf("accepted a private or mixed turn: %+v", items)
		}
	}
	for _, kind := range []string{proto.SourcePatrol, proto.SourceFollowup} {
		run.Source.Kind = kind
		if !accept([]proto.Item{run}) {
			t.Fatalf("refused scheduled input %s", kind)
		}
	}
	if DeliveryTurnFilter(nil) != nil || DeliveryTurnFilter(testFeishuThreadAnchor()) != nil {
		t.Fatal("changed private or topic mirrors")
	}
}

// A default push=every one-off carrying a Feishu thread anchor, created from the main
// conversation, must be isolated into its own execution conversation so its result can reach
// the source topic without keeping the main chat as the run conversation (#25018).
func TestIsolateScheduledConversationForFeishuThreadDelivery(t *testing.T) {
	mayBeMain := func(session string) bool { return session == "main-chat" }

	mainDelivery := &Task{ID: "rt_main_delivery", Repeat: RepeatOnce, SessionID: "main-chat", Delivery: testFeishuThreadAnchor()}
	isolateScheduledConversation(mainDelivery, mayBeMain)
	if mainDelivery.SessionID != "" {
		t.Fatalf("main-sourced delivery one-off SessionID = %q, want cleared", mainDelivery.SessionID)
	}

	group := &Task{Repeat: RepeatOnce, SessionID: "main-chat", Delivery: &TaskDelivery{Channel: channel.Feishu, ChatID: "oc_group"}}
	isolateScheduledConversation(group, mayBeMain)
	if group.SessionID != "" {
		t.Fatal("a one-off group delivery must leave the main conversation")
	}

	group.SessionID = "ordinary-chat"
	isolateScheduledConversation(group, mayBeMain)
	if group.SessionID != "" {
		t.Fatal("unrelated turns in the source chat must never go to the group")
	}

	// A plain main-sourced one-off without a delivery anchor keeps its source session (existing behavior).
	plainMain := &Task{ID: "rt_plain", Repeat: RepeatOnce, SessionID: "main-chat"}
	isolateScheduledConversation(plainMain, mayBeMain)
	if plainMain.SessionID != "main-chat" {
		t.Fatalf("plain main one-off SessionID = %q, want main-chat", plainMain.SessionID)
	}

	// A delivery task sourced from a non-main topic conversation keeps that source session.
	topicDelivery := &Task{ID: "rt_topic", Repeat: RepeatOnce, SessionID: "topic-1", Delivery: testFeishuThreadAnchor()}
	isolateScheduledConversation(topicDelivery, mayBeMain)
	if topicDelivery.SessionID != "topic-1" {
		t.Fatalf("topic-sourced delivery SessionID = %q, want topic-1", topicDelivery.SessionID)
	}

	// A push=asked main one-off is still isolated by the pre-existing clause.
	askedMain := &Task{ID: "rt_asked", Repeat: RepeatOnce, SessionID: "main-chat", Push: PushAsked}
	isolateScheduledConversation(askedMain, mayBeMain)
	if askedMain.SessionID != "" {
		t.Fatalf("push=asked main one-off SessionID = %q, want cleared", askedMain.SessionID)
	}

	// An empty/invalid anchor does not trigger the new clause.
	emptyDelivery := &Task{ID: "rt_empty", Repeat: RepeatOnce, SessionID: "main-chat", Delivery: &TaskDelivery{}}
	isolateScheduledConversation(emptyDelivery, mayBeMain)
	if emptyDelivery.SessionID != "main-chat" {
		t.Fatalf("empty-anchor main one-off SessionID = %q, want main-chat", emptyDelivery.SessionID)
	}
}

// Even when stored data still has SessionID=main plus a delivery anchor, the lookup source must
// return no anchor for the main session so both callers (feishuMirror and the briefing delivery
// port) protect the main DM mirror. Non-main topic sessions still resolve their anchor.
func TestTaskDeliveryForConversationSuppressesMainSessionAtSource(t *testing.T) {
	mainTask := Task{
		ID: "rt_hist_main", Title: "Historical main delivery", Repeat: RepeatOnce,
		MachineID: "server", SessionID: "main-chat", Delivery: testFeishuThreadAnchor(),
	}
	topicTask := Task{
		ID: "rt_topic", Title: "Topic delivery", Repeat: RepeatOnce,
		MachineID: "server", SessionID: "topic-1", Delivery: testFeishuThreadAnchor(),
	}

	c := New(&deliveryGuardTestHost{main: "main-chat", known: true})
	c.sched.Loaded = true
	c.sched.Tasks = []Task{mainTask, topicTask}

	label, delivery := c.TaskDeliveryForConversation(context.Background(), "server", "main-chat")
	if label != "" || delivery != nil {
		t.Fatalf("main session lookup = (%q, %+v), want (\"\", nil)", label, delivery)
	}

	label, delivery = c.TaskDeliveryForConversation(context.Background(), "server", "topic-1")
	if label == "" || delivery == nil || delivery.ThreadID != assistantwire.FeishuThreadID("omt_topic") {
		t.Fatalf("topic session lookup = (%q, %+v), want its delivery anchor", label, delivery)
	}

	mainTask.Delivery.ThreadID = ""
	mainTask.RunMachineID, mainTask.RunSessionID = "server", "main-chat"
	mainTask.LastSessionID = "last"
	c.sched.Tasks = []Task{mainTask}
	if label, d := c.TaskDeliveryForConversation(t.Context(), "server", "main-chat"); label != "" || d != nil {
		t.Fatalf("group targeted the main chat: %q %+v", label, d)
	}
	if _, d := c.TaskDeliveryForConversation(t.Context(), "server", "last"); !IsFeishuDelivery(d) || d.ThreadID != "" {
		t.Fatalf("lost the last run's group: %+v", d)
	}

	// A stored source is not evidence of a scheduled run for a top-level group post.
	mainTask.SessionID = "ordinary-chat"
	c.sched.Tasks = []Task{mainTask}
	if label, d := c.TaskDeliveryForConversation(t.Context(), "server", "ordinary-chat"); label != "" || d != nil {
		t.Fatalf("unrelated source session acquired a group destination: %q %+v", label, d)
	}

	// When the main conversation cannot be identified, the conservative mayBeMain predicate
	// fails closed for every session (the same rule isolateScheduledConversation uses).
	cUnknown := New(&deliveryGuardTestHost{main: "", known: false})
	cUnknown.sched.Loaded = true
	cUnknown.sched.Tasks = []Task{topicTask}
	if label, delivery := cUnknown.TaskDeliveryForConversation(context.Background(), "server", "topic-1"); label != "" || delivery != nil {
		t.Fatalf("unknown-main lookup = (%q, %+v), want fail-closed empty", label, delivery)
	}
}
