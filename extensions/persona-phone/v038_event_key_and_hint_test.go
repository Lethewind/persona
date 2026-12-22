package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// simulatedHubEventQueue mirrors Persona Hub's queueExtensionEvent semantics:
//   - When working is true, events enter relayQueue; an incoming event with the same
//     Key and Replace==true replaces the queued entry in-place (Delivery="replaced").
//   - When working is false and relayQueue is empty, events are delivered immediately
//     (Delivery="delivered") and recorded in delivered.
type simulatedHubEventQueue struct {
	mu        sync.Mutex
	working   bool
	queue     []wire.AssistantEventParams
	delivered []wire.AssistantEventParams
	results   []wire.AssistantEventResult
	notifyCh  chan wire.AssistantEventResult
}

func newSimulatedHubEventQueue(working bool) *simulatedHubEventQueue {
	return &simulatedHubEventQueue{
		working:  working,
		notifyCh: make(chan wire.AssistantEventResult, 16),
	}
}

func (q *simulatedHubEventQueue) handle(_ context.Context, p wire.AssistantEventParams) (wire.AssistantEventResult, error) {
	q.mu.Lock()
	var res wire.AssistantEventResult
	if !q.working && len(q.queue) == 0 {
		q.delivered = append(q.delivered, p)
		res = wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryDelivered}
	} else {
		replaced := false
		if p.Key != "" && p.Replace.Or(true) {
			for i := range q.queue {
				if q.queue[i].Key == p.Key && q.queue[i].ConversationID == p.ConversationID {
					q.queue[i] = p
					replaced = true
					break
				}
			}
		}
		if replaced {
			res = wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryReplaced}
		} else {
			q.queue = append(q.queue, p)
			res = wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryQueued}
		}
	}
	q.results = append(q.results, res)
	q.mu.Unlock()
	q.notifyCh <- res
	return res, nil
}

func (q *simulatedHubEventQueue) waitNext(t *testing.T) wire.AssistantEventResult {
	t.Helper()
	select {
	case res := <-q.notifyCh:
		return res
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for assistant.event delivery")
		return wire.AssistantEventResult{}
	}
}

// TestV038PerTaskEventKeyCoalescesQueuedHandbackOnTerminal verifies that
// maybeNotifyHandback and maybeNotifyTerminal share the same per-task Key
// ("phone_task:<taskID>") with Replace=true so that when handback is still
// queued behind a busy turn, terminal replaces it in-place rather than enqueueing
// two back-to-back events that would fill Android's turns=2 page window.
func TestV038PerTaskEventKeyCoalescesQueuedHandbackOnTerminal(t *testing.T) {
	a, hub := newV036TestApp(t, false)
	sim := newSimulatedHubEventQueue(true) // conversation currently StatusWorking
	hub.onAssistantEvent = sim.handle

	taskID := "7f3c9a12-4b8e-4d1a-9c2f-1e5a8b3d6c01"
	verified := true
	mt := &hubManagedTask{
		deviceID:              "dev_demo_1",
		deviceName:            "ExamplePhone Alpha",
		hub:                   hub,
		originConversationID:  "agy-0730a930-ed50-4300-b827-08f55a594159",
		handbackNotifiedSteps: make(map[int]bool),
		task: remoteTask{
			TaskID: taskID,
			Status: "running",
			Goal:   "查询套餐流量余额",
		},
	}

	// 1. User taps handback while conversation is still busy -> queued under phone_task:<taskID>.
	a.runner.maybeNotifyHandback(mt, 9)
	res1 := sim.waitNext(t)
	if res1.Delivery != wire.AssistantEventDeliveryQueued {
		t.Fatalf("handback delivery = %q, want %q", res1.Delivery, wire.AssistantEventDeliveryQueued)
	}

	// 2. Task reaches done while handback is still queued -> replaces queued handback in-place.
	mt.mu.Lock()
	mt.task.Status = "done"
	mt.task.Answer = "剩余流量 50GB"
	mt.task.Verified = &verified
	mt.mu.Unlock()

	a.runner.maybeNotifyTerminal(mt, 23)
	res2 := sim.waitNext(t)
	if res2.Delivery != wire.AssistantEventDeliveryReplaced {
		t.Fatalf("terminal delivery = %q, want %q", res2.Delivery, wire.AssistantEventDeliveryReplaced)
	}

	sim.mu.Lock()
	defer sim.mu.Unlock()
	if len(sim.queue) != 1 {
		t.Fatalf("queued event count = %d, want 1 (terminal must replace queued handback)", len(sim.queue))
	}
	queued := sim.queue[0]
	wantKey := "phone_task:" + taskID
	if queued.Key != wantKey {
		t.Fatalf("queued event key = %q, want %q", queued.Key, wantKey)
	}
	if queued.Replace != wire.AssistantEventReplaceTrue {
		t.Fatalf("queued event replace = %v, want true", queued.Replace)
	}
	if queued.State != "done" {
		t.Fatalf("queued event state = %q, want done", queued.State)
	}
	if !strings.Contains(queued.Body, "剩余流量 50GB") {
		t.Fatalf("queued terminal body missing final answer: %q", queued.Body)
	}
}

// TestV038DeliveredHandbackDoesNotSuppressSubsequentTerminal verifies that when
// phone_handback has already been delivered to an idle conversation, a later
// phone_terminal with the same per-task Key is still delivered normally and
// never dropped by either Hub or extension-side dedup.
func TestV038DeliveredHandbackDoesNotSuppressSubsequentTerminal(t *testing.T) {
	a, hub := newV036TestApp(t, false)
	sim := newSimulatedHubEventQueue(false) // conversation is idle
	hub.onAssistantEvent = sim.handle

	taskID := "hp-delivered-then-terminal"
	mt := &hubManagedTask{
		deviceID:              "dev_demo_1",
		deviceName:            "ExamplePhone Alpha",
		hub:                   hub,
		originConversationID:  "conv-idle-1",
		handbackNotifiedSteps: make(map[int]bool),
		task: remoteTask{
			TaskID: taskID,
			Status: "running",
			Goal:   "查询余额",
		},
	}

	// 1. Handback fires while conversation is idle -> delivered immediately.
	a.runner.maybeNotifyHandback(mt, 5)
	res1 := sim.waitNext(t)
	if res1.Delivery != wire.AssistantEventDeliveryDelivered {
		t.Fatalf("handback delivery = %q, want %q", res1.Delivery, wire.AssistantEventDeliveryDelivered)
	}

	// Duplicate handback on the same step must still be suppressed by extension-side dedup.
	a.runner.maybeNotifyHandback(mt, 5)

	// 2. Later, task completes -> terminal must still be delivered (not dropped).
	mt.mu.Lock()
	mt.task.Status = "done"
	mt.task.Answer = "余额查询完成"
	mt.mu.Unlock()

	a.runner.maybeNotifyTerminal(mt, 12)
	res2 := sim.waitNext(t)
	if res2.Delivery != wire.AssistantEventDeliveryDelivered {
		t.Fatalf("terminal delivery = %q, want %q", res2.Delivery, wire.AssistantEventDeliveryDelivered)
	}

	// Duplicate terminal must still be suppressed by extension-side dedup.
	a.runner.maybeNotifyTerminal(mt, 12)

	sim.mu.Lock()
	defer sim.mu.Unlock()
	if len(sim.delivered) != 2 {
		t.Fatalf("delivered event count = %d, want 2 (handback + terminal)", len(sim.delivered))
	}
	wantKey := "phone_task:" + taskID
	if sim.delivered[0].Key != wantKey || sim.delivered[0].State != "resumed" {
		t.Fatalf("first delivered event = {Key:%q State:%q}, want {Key:%q State:\"resumed\"}", sim.delivered[0].Key, sim.delivered[0].State, wantKey)
	}
	if sim.delivered[1].Key != wantKey || sim.delivered[1].State != "done" {
		t.Fatalf("second delivered event = {Key:%q State:%q}, want {Key:%q State:\"done\"}", sim.delivered[1].Key, sim.delivered[1].State, wantKey)
	}
}

// TestV038WaitingOnPhoneNextStepHintMentionsAutoWakeNoManualReply verifies the
// updated waiting_on_phone tool guidance tells the assistant that handback
// auto-wakes the conversation via assistant.event and not to ask the user to
// manually reply in chat, while keeping personaphone_wait_task guidance intact.
func TestV038WaitingOnPhoneNextStepHintMentionsAutoWakeNoManualReply(t *testing.T) {
	hint := taskNextStepHint(remoteTask{Status: "waiting_on_phone"})
	for _, want := range []string{
		"已完成，交回控制",
		"assistant.event",
		"do NOT ask the user to manually reply",
		"personaphone_wait_task(timeout_s=25)",
	} {
		if !strings.Contains(hint, want) {
			t.Fatalf("waiting_on_phone hint missing %q:\n%s", want, hint)
		}
	}
}

func TestV038ManifestVersion(t *testing.T) {
	var parsed struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &parsed); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if parsed.ID != "persona-phone" || parsed.Version != "0.4.13" {
		t.Fatalf("manifest = %+v, want persona-phone 0.4.10", parsed)
	}
}
