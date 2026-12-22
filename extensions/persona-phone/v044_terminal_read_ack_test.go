package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// fakeNotifyScheduler replaces the real terminal-wake timer in tests: the grace
// duration is recorded, and fireAll runs the callbacks deterministically.
type fakeNotifyScheduler struct {
	mu     sync.Mutex
	timers []*fakeNotifyTimer
}

type fakeNotifyTimer struct {
	sched   *fakeNotifyScheduler
	fn      func()
	delay   time.Duration
	stopped atomic.Bool
	fired   atomic.Bool
}

func (t *fakeNotifyTimer) Stop() bool {
	if t.fired.Load() {
		return false
	}
	return t.stopped.CompareAndSwap(false, true)
}

func (s *fakeNotifyScheduler) AfterFunc(d time.Duration, f func()) notifyTimer {
	t := &fakeNotifyTimer{sched: s, fn: f, delay: d}
	s.mu.Lock()
	s.timers = append(s.timers, t)
	s.mu.Unlock()
	return t
}

func (s *fakeNotifyScheduler) pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, t := range s.timers {
		if !t.stopped.Load() && !t.fired.Load() {
			n++
		}
	}
	return n
}

func (s *fakeNotifyScheduler) lastDelay() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.timers) == 0 {
		return 0
	}
	return s.timers[len(s.timers)-1].delay
}

func (s *fakeNotifyScheduler) fireAll() {
	s.mu.Lock()
	timers := append([]*fakeNotifyTimer(nil), s.timers...)
	s.mu.Unlock()
	for _, t := range timers {
		if t.stopped.Load() || t.fired.Load() {
			continue
		}
		t.fired.Store(true)
		t.fn()
	}
}

const v044OriginConv = "conv-origin-ack"

func newV044App(t *testing.T) (*app, *fakeDeviceRelayHub, *fakeNotifyScheduler) {
	t.Helper()
	a, hub := newV036TestApp(t, false)
	sched := &fakeNotifyScheduler{}
	a.runner.notifyScheduler = sched
	a.runner.terminalGrace = hubTerminalNotifyGrace
	return a, hub, sched
}

func newV044Task(hub *fakeDeviceRelayHub, status string) *hubManagedTask {
	verified := true
	return &hubManagedTask{
		deviceID:              "dev_demo_1",
		deviceName:            "ExamplePhone Alpha",
		hub:                   hub,
		originConversationID:  v044OriginConv,
		handbackNotifiedSteps: make(map[int]bool),
		notifyCh:              make(chan struct{}),
		task: remoteTask{
			TaskID:   "hp_ack_test",
			Status:   status,
			Goal:     "check the balance",
			Answer:   "balance is 50 GB",
			Verified: &verified,
		},
	}
}

func v044RegisterTask(a *app, mt *hubManagedTask) {
	a.runner.mu.Lock()
	a.runner.tasks[mt.task.TaskID] = mt
	a.runner.order = append([]string{mt.task.TaskID}, a.runner.order...)
	a.runner.mu.Unlock()
}

func v044AssistantEventCount(hub *fakeDeviceRelayHub) int {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	return len(hub.assistantEvents)
}

// A done result read through wait_task's initial terminal snapshot cancels the
// grace timer and stays silent.
func TestV044DoneAckByInitialTerminalWaitStaysSilent(t *testing.T) {
	a, hub, sched := newV044App(t)
	mt := newV044Task(hub, "done")
	v044RegisterTask(a, mt)

	a.runner.maybeNotifyTerminal(mt, 3)
	if sched.pending() != 1 {
		t.Fatalf("pending grace timers = %d, want 1", sched.pending())
	}
	if got := sched.lastDelay(); got != hubTerminalNotifyGrace {
		t.Fatalf("grace = %v, want %v", got, hubTerminalNotifyGrace)
	}
	// Idempotent while the grace is pending.
	a.runner.maybeNotifyTerminal(mt, 3)
	if sched.pending() != 1 {
		t.Fatalf("second maybeNotifyTerminal scheduled another timer: %d", sched.pending())
	}

	ctx := withOriginConversationID(context.Background(), v044OriginConv)
	snap, ok, err := a.runner.wait(ctx, mt.deviceID, mt.task.TaskID, 1)
	if err != nil || !ok || snap.Status != "done" {
		t.Fatalf("wait = %+v ok=%t err=%v", snap, ok, err)
	}
	if snap.Changed == nil || *snap.Changed {
		t.Fatalf("initial terminal snapshot changed = %v, want false", snap.Changed)
	}
	if !mt.terminalRead {
		t.Fatal("origin terminal read was not acknowledged")
	}
	sched.fireAll()
	time.Sleep(50 * time.Millisecond)
	if n := v044AssistantEventCount(hub); n != 0 {
		t.Fatalf("read terminal result still woke the conversation: %d events", n)
	}
}

// An unread done result wakes its origin conversation exactly once after the
// bounded grace, including when verified=false.
func TestV044UnattendedDoneNotifiesOnceAfterGrace(t *testing.T) {
	a, hub, sched := newV044App(t)
	mt := newV044Task(hub, "done")
	verified := false
	mt.task.Verified = &verified
	v044RegisterTask(a, mt)

	a.runner.maybeNotifyTerminal(mt, 4)
	if n := v044AssistantEventCount(hub); n != 0 {
		t.Fatalf("event dispatched before grace: %d", n)
	}
	sched.fireAll()
	events := waitForAssistantEventCount(t, hub, 1, 2*time.Second)
	if len(events) != 1 {
		t.Fatalf("terminal events = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.ConversationID != wire.AssistantConversationID(v044OriginConv) {
		t.Fatalf("event conversation = %q", ev.ConversationID)
	}
	if ev.Key != phoneTaskEventKey(mt.task.TaskID) || ev.State != "done" {
		t.Fatalf("unexpected event key/state: %q %q", ev.Key, ev.State)
	}
	if !strings.Contains(ev.Body, "verified=false") {
		t.Fatalf("verified=false missing from body: %q", ev.Body)
	}
	a.runner.maybeNotifyTerminal(mt, 4)
	sched.fireAll()
	time.Sleep(80 * time.Millisecond)
	if n := v044AssistantEventCount(hub); n != 1 {
		t.Fatalf("terminal wake duplicated: %d events", n)
	}
}

// Status and complete export reads from the origin also acknowledge; a partial
// export or an export of a failure does not.
func TestV044StatusAndExportAckSemantics(t *testing.T) {
	a, hub, sched := newV044App(t)

	statusMT := newV044Task(hub, "done")
	statusMT.task.TaskID = "hp_ack_status"
	v044RegisterTask(a, statusMT)
	a.runner.maybeNotifyTerminal(statusMT, 1)
	if _, ok := a.runner.readStatus(statusMT.deviceID, statusMT.task.TaskID, v044OriginConv); !ok {
		t.Fatal("readStatus did not find the task")
	}
	if !statusMT.terminalRead {
		t.Fatal("origin status read was not acknowledged")
	}

	exportMT := newV044Task(hub, "done")
	exportMT.task.TaskID = "hp_ack_export"
	v044RegisterTask(a, exportMT)
	a.runner.maybeNotifyTerminal(exportMT, 1)
	rec, ok, err := a.runner.export(exportMT.deviceID, exportMT.task.TaskID, v044OriginConv)
	if err != nil || !ok || rec.Partial {
		t.Fatalf("export = %+v ok=%t err=%v", rec, ok, err)
	}
	if !exportMT.terminalRead {
		t.Fatal("origin complete terminal export was not acknowledged")
	}

	partialMT := newV044Task(hub, "running")
	partialMT.task.TaskID = "hp_ack_partial"
	v044RegisterTask(a, partialMT)
	prec, _, _ := a.runner.export(partialMT.deviceID, partialMT.task.TaskID, v044OriginConv)
	if !prec.Partial {
		t.Fatal("expected a partial export for a running task")
	}
	if partialMT.terminalRead {
		t.Fatal("partial export must not acknowledge a terminal read")
	}

	failedExportMT := newV044Task(hub, "failed")
	failedExportMT.task.TaskID = "hp_ack_failed_export"
	failedExportMT.task.Answer = ""
	v044RegisterTask(a, failedExportMT)
	if _, _, err := a.runner.export(failedExportMT.deviceID, failedExportMT.task.TaskID, v044OriginConv); err != nil {
		t.Fatalf("failed export: %v", err)
	}
	if failedExportMT.terminalRead {
		t.Fatal("failure export must not suppress the prompt failure wake")
	}

	sched.fireAll()
	time.Sleep(80 * time.Millisecond)
	if n := v044AssistantEventCount(hub); n != 0 {
		t.Fatalf("acked tasks produced %d events", n)
	}
}

// Reads by another conversation never acknowledge the origin's result.
func TestV044NonOriginReadsDoNotAck(t *testing.T) {
	a, hub, sched := newV044App(t)
	mt := newV044Task(hub, "done")
	v044RegisterTask(a, mt)
	a.runner.maybeNotifyTerminal(mt, 1)

	otherCtx := withOriginConversationID(context.Background(), "conv-someone-else")
	if _, _, err := a.runner.wait(otherCtx, mt.deviceID, mt.task.TaskID, 1); err != nil {
		t.Fatalf("non-origin wait: %v", err)
	}
	if _, ok := a.runner.readStatus(mt.deviceID, mt.task.TaskID, "conv-someone-else"); !ok {
		t.Fatal("non-origin status read failed")
	}
	if _, _, err := a.runner.export(mt.deviceID, mt.task.TaskID, "conv-someone-else"); err != nil {
		t.Fatalf("non-origin export: %v", err)
	}
	if mt.terminalRead {
		t.Fatal("non-origin read acknowledged the origin's terminal result")
	}
	sched.fireAll()
	events := waitForAssistantEventCount(t, hub, 1, 2*time.Second)
	if len(events) != 1 {
		t.Fatalf("unread result events = %d, want 1", len(events))
	}
}

// A failure is dispatched immediately even with a long configured grace.
func TestV044FailureIsPromptWithoutGrace(t *testing.T) {
	a, hub, _ := newV044App(t)
	a.runner.terminalGrace = time.Hour
	mt := newV044Task(hub, "failed")
	mt.task.TaskID = "hp_ack_fail_prompt"
	mt.task.Reason = "model crashed"
	v044RegisterTask(a, mt)

	a.runner.maybeNotifyTerminal(mt, 2)
	events := waitForAssistantEventCount(t, hub, 1, time.Second)
	if len(events) != 1 || events[0].State != "failed" {
		t.Fatalf("prompt failure events = %+v", events)
	}
}

// A failure while the origin is blocked in wait_task is delivered by that wait
// result instead of a duplicate wake, matching the previous behavior.
func TestV044FailureWhileOriginWaitsIsNotDuplicated(t *testing.T) {
	a, hub, _ := newV044App(t)
	mt := newV044Task(hub, "running")
	mt.task.TaskID = "hp_ack_fail_wait"
	v044RegisterTask(a, mt)

	ctx := withOriginConversationID(context.Background(), v044OriginConv)
	waitDone := make(chan remoteTask, 1)
	go func() {
		rt, _, _ := a.runner.wait(ctx, mt.deviceID, mt.task.TaskID, 5)
		waitDone <- rt
	}()
	deadline := time.Now().Add(2 * time.Second)
	for mt.originWaiters.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if mt.originWaiters.Load() == 0 {
		t.Fatal("origin wait did not register")
	}

	mt.mu.Lock()
	mt.task.Status = "failed"
	mt.task.Reason = "device gone"
	mt.mu.Unlock()
	a.runner.maybeNotifyTerminal(mt, 5)
	mt.mu.Lock()
	mt.signalLocked()
	mt.mu.Unlock()

	select {
	case rt := <-waitDone:
		if rt.Status != "failed" {
			t.Fatalf("wait returned status %q, want failed", rt.Status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("wait did not return the failure")
	}
	time.Sleep(80 * time.Millisecond)
	if n := v044AssistantEventCount(hub); n != 0 {
		t.Fatalf("failure duplicated as a wake while origin waited: %d", n)
	}
}

// A cancelled wait is not a read: the result is still delivered later exactly once.
func TestV044CancelledWaitDoesNotAckOrDrop(t *testing.T) {
	a, hub, sched := newV044App(t)
	mt := newV044Task(hub, "running")
	mt.task.TaskID = "hp_ack_cancel"
	v044RegisterTask(a, mt)

	waitCtx, cancel := context.WithCancel(withOriginConversationID(context.Background(), v044OriginConv))
	waitErr := make(chan error, 1)
	go func() {
		_, _, err := a.runner.wait(waitCtx, mt.deviceID, mt.task.TaskID, 5)
		waitErr <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for mt.originWaiters.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-waitErr:
		if err == nil {
			t.Fatal("cancelled wait returned no error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("wait did not return after cancellation")
	}

	mt.mu.Lock()
	mt.task.Status = "done"
	mt.signalLocked()
	mt.mu.Unlock()
	a.runner.maybeNotifyTerminal(mt, 6)
	sched.fireAll()
	waitForAssistantEventCount(t, hub, 1, 2*time.Second)
	if n := v044AssistantEventCount(hub); n != 1 {
		t.Fatalf("unacknowledged result events = %d, want 1", n)
	}
}

// Late polls after the wake are silent, and each task decides independently.
func TestV044LatePollAndPerTaskIndependence(t *testing.T) {
	a, hub, sched := newV044App(t)
	readMT := newV044Task(hub, "done")
	readMT.task.TaskID = "hp_ack_read"
	unreadMT := newV044Task(hub, "done")
	unreadMT.task.TaskID = "hp_ack_unread"
	v044RegisterTask(a, readMT)
	v044RegisterTask(a, unreadMT)

	a.runner.maybeNotifyTerminal(readMT, 1)
	a.runner.maybeNotifyTerminal(unreadMT, 1)
	if _, ok := a.runner.readStatus(readMT.deviceID, readMT.task.TaskID, v044OriginConv); !ok {
		t.Fatal("status read failed")
	}
	sched.fireAll()
	events := waitForAssistantEventCount(t, hub, 1, 2*time.Second)
	time.Sleep(80 * time.Millisecond)
	events = waitForAssistantEventCount(t, hub, 1, time.Second)
	if len(events) != 1 {
		t.Fatalf("events = %d, want only the unread task", len(events))
	}
	if events[0].Key != phoneTaskEventKey(unreadMT.task.TaskID) {
		t.Fatalf("wrong task woke: %q", events[0].Key)
	}

	// Late polls on both tasks return terminal snapshots without a second event.
	ctx := withOriginConversationID(context.Background(), v044OriginConv)
	if _, _, err := a.runner.wait(ctx, unreadMT.deviceID, unreadMT.task.TaskID, 1); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.runner.readStatus(unreadMT.deviceID, unreadMT.task.TaskID, v044OriginConv); !ok {
		t.Fatal("late status failed")
	}
	time.Sleep(80 * time.Millisecond)
	if n := v044AssistantEventCount(hub); n != 1 {
		t.Fatalf("late poll duplicated the wake: %d", n)
	}
}

// A handback wake is still prompt when a non-origin conversation is waiting;
// only the origin's own wait suppresses it.
func TestV044HandbackPromptWithNonOriginWaiter(t *testing.T) {
	a, hub, _ := newV044App(t)
	mt := newV044Task(hub, "running")
	mt.task.TaskID = "hp_ack_handback"
	v044RegisterTask(a, mt)

	ctx, cancel := context.WithCancel(withOriginConversationID(context.Background(), "conv-other-waiter"))
	defer cancel()
	go func() {
		_, _, _ = a.runner.wait(ctx, mt.deviceID, mt.task.TaskID, 5)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for mt.activeWaiters.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	a.runner.maybeNotifyHandback(mt, 7)
	events := waitForAssistantEventCount(t, hub, 1, 2*time.Second)
	if len(events) != 1 || events[0].State != "resumed" {
		t.Fatalf("handback events = %+v", events)
	}
	if events[0].ConversationID != wire.AssistantConversationID(v044OriginConv) {
		t.Fatalf("handback went to %q", events[0].ConversationID)
	}
}

// The status and export tools must pass the caller conversation_id through to
// the acknowledgement, not just the internal runner API.
func TestV044ToolWiringAcksOriginConversation(t *testing.T) {
	a, hub, sched := newV044App(t)
	statusMT := newV044Task(hub, "done")
	statusMT.task.TaskID = "hp_ack_tool_status"
	exportMT := newV044Task(hub, "done")
	exportMT.task.TaskID = "hp_ack_tool_export"
	v044RegisterTask(a, statusMT)
	v044RegisterTask(a, exportMT)
	a.runner.maybeNotifyTerminal(statusMT, 1)
	a.runner.maybeNotifyTerminal(exportMT, 1)

	ctx := withOriginConversationID(context.Background(), v044OriginConv)
	out, err := a.callTool(ctx, "personaphone_task_status", mustJSON(map[string]any{"task_id": statusMT.task.TaskID}))
	if err != nil {
		t.Fatalf("task_status: %v", err)
	}
	if !strings.Contains(out, "balance is 50 GB") {
		t.Fatalf("task_status output missing answer: %q", out)
	}
	if !statusMT.terminalRead {
		t.Fatal("task_status did not acknowledge the origin read")
	}
	if _, err := a.callTool(ctx, "personaphone_export_task", mustJSON(map[string]any{"task_id": exportMT.task.TaskID})); err != nil {
		t.Fatalf("export_task: %v", err)
	}
	if !exportMT.terminalRead {
		t.Fatal("export_task did not acknowledge the origin read")
	}
	sched.fireAll()
	time.Sleep(80 * time.Millisecond)
	if n := v044AssistantEventCount(hub); n != 0 {
		t.Fatalf("tool reads left %d stale wakes", n)
	}
}

// Concurrent ack and grace firing must never emit two terminal wakes.
func TestV044AckRaceEmitsAtMostOnce(t *testing.T) {
	a, hub, sched := newV044App(t)
	for i := 0; i < 50; i++ {
		mt := newV044Task(hub, "done")
		mt.task.TaskID = "hp_ack_race_" + strings.Repeat("x", i%3) + jsonNumber(i)
		v044RegisterTask(a, mt)
		before := v044AssistantEventCount(hub)
		a.runner.maybeNotifyTerminal(mt, 1)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			a.runner.readStatus(mt.deviceID, mt.task.TaskID, v044OriginConv)
		}()
		go func() {
			defer wg.Done()
			sched.fireAll()
		}()
		wg.Wait()
		time.Sleep(5 * time.Millisecond)
		if delta := v044AssistantEventCount(hub) - before; delta > 1 {
			t.Fatalf("iteration %d emitted %d terminal wakes", i, delta)
		}
		if !mt.terminalRead {
			t.Fatalf("iteration %d lost the successful read ack", i)
		}
	}
}

func jsonNumber(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}
