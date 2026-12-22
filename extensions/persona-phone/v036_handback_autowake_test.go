package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func newV036TestApp(t *testing.T, requireConfirm bool) (*app, *fakeDeviceRelayHub) {
	t.Helper()
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_1", "ExamplePhone Alpha", "EX-ALPHA1"))
	a := newApp()
	a.runner.overlayPollMs = 15 * time.Millisecond
	// Keep the real (short) grace for existing integration tests; deterministic
	// terminal-ack tests inject a fake notifyScheduler instead.
	a.runner.terminalGrace = 25 * time.Millisecond
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": requireConfirm}), hub); err != nil {
		t.Fatalf("initWithHub: %v", err)
	}
	return a, hub
}

func waitForAssistantEventCount(t *testing.T, hub *fakeDeviceRelayHub, want int, timeout time.Duration) []wire.AssistantEventParams {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		hub.mu.Lock()
		n := len(hub.assistantEvents)
		cp := append([]wire.AssistantEventParams(nil), hub.assistantEvents...)
		hub.mu.Unlock()
		if n >= want {
			return cp
		}
		<-time.After(15 * time.Millisecond)
	}
	hub.mu.Lock()
	cp := append([]wire.AssistantEventParams(nil), hub.assistantEvents...)
	hub.mu.Unlock()
	t.Fatalf("timed out waiting for %d assistant.event calls, got %d: %+v", want, len(cp), cp)
	return nil
}

// 1. Handback with activeWaiters == 0 triggers AssistantEvent to exact originConversationID & deterministic key.
// 2. Also verifies connector.actions.do extracts call_context.conversation_id into originConversationID cleanly without mixing with pp-* conversation.
// 3. Also verifies terminal fallback (phone_terminal:<task_id>) fires once when task finishes with no active waiter.
func TestV036HandbackAutoWakeNoActiveWaiterAndOriginBinding(t *testing.T) {
	a, hub := newV036TestApp(t, true)
	var resumed atomic.Bool
	var modelCalls atomic.Int32
	gateEntered := make(chan struct{}, 1)
	allowFinish := make(chan struct{})

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpObserve:
			return okCallResult(p, screenObserveResponse{
				SnapshotID: "snap_1",
				TopPackage: "com.example.shop",
				Width:      1080,
				Height:     2400,
				Elements:   []screenElement{{Ref: "@e1", Role: "button", Name: "Pay", Clickable: true}},
			}), nil
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			if req.Status == "waiting_on_phone" {
				select {
				case gateEntered <- struct{}{}:
				default:
				}
			}
			return okCallResult(p, screenSessionResponse{
				TaskID: req.TaskID,
				OverlayControl: overlayControlState{
					ResumedFromPhone: resumed.Load(),
				},
			}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		if modelCalls.Add(1) == 1 {
			return wire.ModelCompleteResult{
				Model: "test",
				JSON:  json.RawMessage(`{"action":"hand_to_user","reason":"请完成滑块验证"}`),
			}, nil
		}
		<-allowFinish
		return wire.ModelCompleteResult{
			Model: "test",
			JSON:  json.RawMessage(`{"action":"finish","answer":"订单已提交","verified":true}`),
		}, nil
	}

	rawParams, _ := json.Marshal(map[string]any{
		"contribution":    connectorID,
		"request_id":      "req-autowake-1",
		"name":            "personaphone_run_task",
		"conversation_id": "conv-origin-side-42",
		"args":            map[string]any{"goal": "下单买咖啡"},
	})
	res, err := a.connector(context.Background(), "actions.do", rawParams)
	if err != nil {
		t.Fatalf("actions.do failed: %v", err)
	}
	text := res.(map[string]any)["text"].(string)
	taskID := extractStartedTaskID(t, text)

	// Confirm originConversationID is bound separately from internal pp-* conversation ID.
	mt := a.runner.find("dev_demo_1", taskID)
	if mt == nil {
		t.Fatalf("managed task %s not found", taskID)
	}
	if mt.originConversationID != "conv-origin-side-42" {
		t.Fatalf("originConversationID = %q, want conv-origin-side-42", mt.originConversationID)
	}
	if mt.task.Conversation == "conv-origin-side-42" || !strings.HasPrefix(mt.task.Conversation, "pp-") {
		t.Fatalf("internal task.Conversation = %q should remain independent pp-* id", mt.task.Conversation)
	}

	select {
	case <-gateEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for waiting_on_phone gate")
	}

	// Simulate user tapping handback on phone while origin conversation has no active waiter.
	resumed.Store(true)

	events := waitForAssistantEventCount(t, hub, 1, 3*time.Second)
	ev := events[0]
	if ev.ConversationID != "conv-origin-side-42" {
		t.Fatalf("handback event conversation_id = %q, want conv-origin-side-42", ev.ConversationID)
	}
	if ev.Key != "phone_task:"+taskID {
		t.Fatalf("handback event key = %q, want phone_task:%s", ev.Key, taskID)
	}
	if ev.State != "resumed" {
		t.Fatalf("handback event state = %q, want resumed", ev.State)
	}
	if ev.Replace != wire.AssistantEventReplaceTrue {
		t.Fatalf("handback event replace = %v, want true", ev.Replace)
	}
	if !strings.Contains(ev.ActionHint, "personaphone_wait_task") || !strings.Contains(ev.ActionHint, taskID) {
		t.Fatalf("handback event action_hint missing wait_task guidance: %q", ev.ActionHint)
	}

	// Allow task to finish with no active waiter -> terminal fallback event fires once!
	close(allowFinish)
	events = waitForAssistantEventCount(t, hub, 2, 3*time.Second)
	term := events[1]
	if term.ConversationID != "conv-origin-side-42" {
		t.Fatalf("terminal event conversation_id = %q, want conv-origin-side-42", term.ConversationID)
	}
	if term.Key != "phone_task:"+taskID {
		t.Fatalf("terminal event key = %q, want phone_task:%s", term.Key, taskID)
	}
	if term.State != "done" {
		t.Fatalf("terminal event state = %q, want done", term.State)
	}
	if !strings.Contains(term.Body, "verified=true") || !strings.Contains(term.Body, "订单已提交") {
		t.Fatalf("terminal event body missing expected summary: %q", term.Body)
	}
	// Ensure terminal fallback is idempotent (calling again emits nothing).
	a.runner.maybeNotifyTerminal(mt, 2)
	<-time.After(80 * time.Millisecond)
	hub.mu.Lock()
	finalCount := len(hub.assistantEvents)
	hub.mu.Unlock()
	if finalCount != 2 {
		t.Fatalf("expected exactly 2 events (handback + terminal), got %d", finalCount)
	}
}

// 4. activeWaiters > 0 suppresses duplicate AssistantEvent while session is already blocked in wait_task.
func TestV036HandbackSuppressedWhenActiveWaiterPresent(t *testing.T) {
	a, hub := newV036TestApp(t, false)
	var resumed atomic.Bool
	var modelCalls atomic.Int32
	gateEntered := make(chan struct{}, 1)
	allowFinish := make(chan struct{})

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpObserve:
			return okCallResult(p, screenObserveResponse{SnapshotID: "snap_1", TopPackage: "com.example.app", Width: 1080, Height: 2400}), nil
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			if req.Status == "waiting_on_phone" {
				select {
				case gateEntered <- struct{}{}:
				default:
				}
			}
			return okCallResult(p, screenSessionResponse{
				TaskID:         req.TaskID,
				OverlayControl: overlayControlState{ResumedFromPhone: resumed.Load()},
			}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		if modelCalls.Add(1) == 1 {
			return wire.ModelCompleteResult{
				Model: "test",
				JSON:  json.RawMessage(`{"action":"hand_to_user","reason":"请指纹确认"}`),
			}, nil
		}
		<-allowFinish
		return wire.ModelCompleteResult{
			Model: "test",
			JSON:  json.RawMessage(`{"action":"finish","answer":"完成","verified":true}`),
		}, nil
	}

	dev := deviceEntry{id: "dev_demo_1", name: "ExamplePhone Alpha", online: true, enabled: true, ready: true}
	task, err := a.runner.startWithOrigin(dev, hub, a.bridge, "指纹支付", "", "", "conv-waiter-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-gateEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for gate")
	}

	// Start an active wait_task while in waiting_on_phone.
	waitDone := make(chan remoteTask, 1)
	go func() {
		// The waiter is the origin conversation, so it may suppress the duplicate
		// handback wake while it is blocked in wait_task.
		waitCtx := withOriginConversationID(context.Background(), "conv-waiter-1")
		rt, _, _ := a.runner.wait(waitCtx, dev.id, task.TaskID, 5)
		waitDone <- rt
	}()

	// Wait until activeWaiters == 1.
	mt := a.runner.find(dev.id, task.TaskID)
	deadline := time.Now().Add(2 * time.Second)
	for mt.activeWaiters.Load() == 0 && time.Now().Before(deadline) {
		<-time.After(10 * time.Millisecond)
	}
	if mt.activeWaiters.Load() == 0 {
		t.Fatal("expected activeWaiters > 0")
	}

	resumed.Store(true)
	select {
	case <-waitDone:
	case <-time.After(3 * time.Second):
		t.Fatal("wait_task did not return after resume")
	}
	<-time.After(100 * time.Millisecond)

	hub.mu.Lock()
	handbackEvents := len(hub.assistantEvents)
	hub.mu.Unlock()
	if handbackEvents != 0 {
		t.Fatalf("expected 0 handback events while activeWaiter was present, got %d", handbackEvents)
	}

	close(allowFinish)
}

// 5. Duplicate handback notification on same step is idempotent (emits at most once).
// 6. Cancelled task or task without originConversationID never emits AssistantEvent.
// 7. AssistantEvent error (e.g. permission_denied) never interrupts task completion.
// 8. Secret/OTP scrubbing ensures raw OTP digits never leak into AssistantEvent body.
func TestV036DebounceNoOriginCancelledPermissionErrorAndScrubbing(t *testing.T) {
	a, hub := newV036TestApp(t, false)
	dev := deviceEntry{id: "dev_demo_1", name: "ExamplePhone Alpha", online: true, enabled: true, ready: true}

	// A. Duplicate maybeNotifyHandback on same step emits only once, and scrubs OTP secrets.
	mt := &hubManagedTask{
		deviceID:              dev.id,
		deviceName:            dev.name,
		hub:                   hub,
		originConversationID:  "conv-scrub-1",
		handbackNotifiedSteps: make(map[int]bool),
		task: remoteTask{
			TaskID: "hp_scrub_1",
			Status: "running",
			Goal:   "用验证码 849201 登录账号",
		},
	}
	mt.addSecretLocked("849201")
	a.runner.maybeNotifyHandback(mt, 3)
	a.runner.maybeNotifyHandback(mt, 3) // duplicate on same step
	events := waitForAssistantEventCount(t, hub, 1, 2*time.Second)
	<-time.After(60 * time.Millisecond)
	hub.mu.Lock()
	n := len(hub.assistantEvents)
	hub.mu.Unlock()
	if n != 1 {
		t.Fatalf("duplicate handback emitted %d events, want 1", n)
	}
	if strings.Contains(events[0].Body, "849201") || strings.Contains(events[0].Title, "849201") || strings.Contains(events[0].ActionHint, "849201") {
		t.Fatalf("OTP secret leaked in handback event: %+v", events[0])
	}

	// B. No originConversationID -> never emits (no main-conversation cross-talk).
	mtNoOrigin := &hubManagedTask{
		deviceID:              dev.id,
		deviceName:            dev.name,
		hub:                   hub,
		originConversationID:  "",
		handbackNotifiedSteps: make(map[int]bool),
		task:                  remoteTask{TaskID: "hp_no_origin", Status: "running", Goal: "test"},
	}
	a.runner.maybeNotifyHandback(mtNoOrigin, 1)
	mtNoOrigin.task.Status = "done"
	a.runner.maybeNotifyTerminal(mtNoOrigin, 1)

	// C. Cancelled task -> never emits handback or terminal event.
	mtCancelled := &hubManagedTask{
		deviceID:              dev.id,
		deviceName:            dev.name,
		hub:                   hub,
		originConversationID:  "conv-cancel-1",
		handbackNotifiedSteps: make(map[int]bool),
		notifyCh:              make(chan struct{}),
		task:                  remoteTask{TaskID: "hp_cancel_1", Status: "running", Goal: "test"},
	}
	a.runner.finishCancelled(mtCancelled, 2, "user cancelled")
	a.runner.maybeNotifyHandback(mtCancelled, 2)
	a.runner.maybeNotifyTerminal(mtCancelled, 2)

	<-time.After(80 * time.Millisecond)
	hub.mu.Lock()
	afterNoOriginAndCancel := len(hub.assistantEvents)
	hub.mu.Unlock()
	if afterNoOriginAndCancel != 1 {
		t.Fatalf("no-origin / cancelled tasks emitted unexpected events: total=%d, want 1", afterNoOriginAndCancel)
	}

	// D. AssistantEvent permission_denied error does NOT break task completion.
	a2, hub2 := newV036TestApp(t, false)
	var resumed2 atomic.Bool
	var calls2 atomic.Int32
	gate2 := make(chan struct{}, 1)
	hub2.onAssistantEvent = func(_ context.Context, _ wire.AssistantEventParams) (wire.AssistantEventResult, error) {
		return wire.AssistantEventResult{}, &ext.Error{Code: "permission_denied", Message: "assistant.events not granted"}
	}
	hub2.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpObserve:
			return okCallResult(p, screenObserveResponse{SnapshotID: "snap_1", TopPackage: "com.example.app", Width: 1080, Height: 2400}), nil
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			if req.Status == "waiting_on_phone" {
				select {
				case gate2 <- struct{}{}:
				default:
				}
			}
			return okCallResult(p, screenSessionResponse{
				TaskID:         req.TaskID,
				OverlayControl: overlayControlState{ResumedFromPhone: resumed2.Load()},
			}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub2.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		if calls2.Add(1) == 1 {
			return wire.ModelCompleteResult{
				Model: "test",
				JSON:  json.RawMessage(`{"action":"hand_to_user","reason":"请验证"}`),
			}, nil
		}
		return wire.ModelCompleteResult{
			Model: "test",
			JSON:  json.RawMessage(`{"action":"finish","answer":"顺利完成","verified":true}`),
		}, nil
	}

	t2, err := a2.runner.startWithOrigin(dev, hub2, a2.bridge, "测试权限拒绝降级", "", "", "conv-perm-denied", nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-gate2:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for gate2")
	}
	resumed2.Store(true)

	// Poll task status until done (must succeed despite permission_denied on AssistantEvent).
	var finalTask remoteTask
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if mt2 := a2.runner.find(dev.id, t2.TaskID); mt2 != nil {
			mt2.mu.Lock()
			st := mt2.snapshotLocked()
			mt2.mu.Unlock()
			if st.Status == "done" {
				finalTask = st
				break
			}
		}
		<-time.After(25 * time.Millisecond)
	}
	if finalTask.Status != "done" {
		t.Fatalf("task failed to complete when AssistantEvent returned permission_denied: %+v", finalTask)
	}
	waitForAssistantEventCount(t, hub2, 1, 2*time.Second)
}
