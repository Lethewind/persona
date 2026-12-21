//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func a2aVirtualClock(s *Service, start time.Time) (*time.Time, *sync.Mutex) {
	now := start
	var mu sync.Mutex
	s.a2aWakes.Mu.Lock()
	s.a2aWakes.NowFn = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	s.a2aWakes.Mu.Unlock()
	return &now, &mu
}

func reportA2A(t *testing.T, s *Service, ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, target a2aRef, taskID, msgID, state, text string) {
	t.Helper()
	if _, err := s.a2aMutate(ctx, st, cfg, a2aSessionCaller(target), taskID, func(tk *a2aTask) (bool, error) {
		return a2aReport(tk, target, msgID, state, text)
	}); err != nil {
		t.Fatalf("a2aReport(%s): %v", msgID, err)
	}
}

func startAndProcessA2A(t *testing.T, s *Service, ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, caller a2aCaller, to a2aRef, reqID, text string, wake bool) *a2aTask {
	t.Helper()
	tk, err := s.a2aStart(ctx, st, cfg, caller, to, reqID, "", text, wake, nil)
	if err != nil {
		t.Fatalf("a2aStart(%s): %v", reqID, err)
	}
	if err := s.a2aProcess(ctx, st, cfg, tk); err != nil {
		t.Fatalf("a2aProcess(%s): %v", reqID, err)
	}
	return tk
}

func sendA2AToolView(t *testing.T, s *Service, ctx context.Context, from a2aRef, args map[string]any) a2aTaskView {
	raw, _ := json.Marshal(args)
	res := s.a2aTool(ctx, from, "a2a_send", raw)
	if res.IsError {
		t.Fatalf("a2a_send failed: %s", resultText(res))
	}
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil {
		t.Fatalf("decode a2a_send view: %v (%s)", err, resultText(res))
	}
	return view
}

func waitTaskWorking(t *testing.T, ctx context.Context, st a2aStore, id, msg string) {
	waitFor(t, msg, func() bool {
		cur, err := decodeA2A(st.A2AGet(ctx, id))
		return err == nil && cur != nil && cur.State == a2aWorking
	})
}

func advanceClock(now *time.Time, mu *sync.Mutex, d time.Duration) {
	mu.Lock()
	*now = now.Add(d)
	mu.Unlock()
}

func TestA2ANewRequestWakesIdleReleasedAssistantConversation(t *testing.T) {
	s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
	ctx := t.Context()

	view := sendA2AToolView(t, s, ctx, caller.Ref, map[string]any{"machine_id": target.Machine, "session_id": target.Session, "message_id": "wake-req-1", "text": "Please summarize the build status."})
	if view.ID == "" {
		t.Fatalf("missing task_id: %+v", view)
	}
	if !strings.Contains(view.WaitingReason, "Waking the idle-released assistant conversation") {
		t.Fatalf("initial waiting_reason = %q, want wake explanation", view.WaitingReason)
	}
	task, err := decodeA2A(st.A2AGet(ctx, view.ID))
	if err != nil || task == nil {
		t.Fatalf("load task: %v %v", task, err)
	}
	if err := s.a2aProcess(ctx, st, cfg, task); err != nil {
		t.Fatalf("a2aProcess: %v", err)
	}
	waitFor(t, "idle-released assistant conversation to be woken and receive the request", func() bool {
		cur, err := decodeA2A(st.A2AGet(ctx, view.ID))
		return len(h.sentCalls()) == 1 && err == nil && cur != nil && cur.State == a2aWorking && cur.Events[0].Delivery == a2aDelivered
	})
	calls := h.sentCalls()
	if len(calls) != 1 || calls[0].Device != target.Machine || calls[0].Method != "session.a2a.send" {
		t.Fatalf("unexpected wake calls: %+v", calls)
	}
	var p struct {
		SessionID string `json:"session_id"`
		Text      string `json:"text"`
		Wake      bool   `json:"a2a_wake_on_send"`
	}
	if err := json.Unmarshal(calls[0].Params, &p); err != nil || p.SessionID != target.Session || !p.Wake || !strings.Contains(p.Text, "Please summarize the build status.") {
		t.Fatalf("wake call params = %+v (%v)", p, err)
	}
	h.mu.Lock()
	h.sessions[target.Machine][0].Status = proto.StatusDone
	h.sessions[caller.Ref.Machine][0].Status = proto.StatusDone
	h.mu.Unlock()
	repArgs, _ := json.Marshal(map[string]any{"task_id": view.ID, "message_id": "wake-rep-1", "state": a2aComplete, "text": "Build is green."})
	if rep := s.a2aTool(ctx, target, "a2a_report", repArgs); rep.IsError {
		t.Fatalf("a2a_report failed: %s", resultText(rep))
	}
	task = processMemA2A(t, s, st, cfg, view.ID)
	if task.State != a2aComplete || task.Events[len(task.Events)-1].Delivery != a2aDelivered {
		t.Fatalf("reply after wake was not delivered to sender: %+v", task)
	}
	calls = h.sentCalls()
	if len(calls) != 2 || calls[1].Device != caller.Ref.Machine || !strings.Contains(string(calls[1].Params), "Build is green.") {
		t.Fatalf("sender did not receive assistant reply: %+v", calls)
	}
	side := a2aRef{target.Machine, "side-assistant-0001"}
	h.mu.Lock()
	h.sessions[target.Machine] = append(h.sessions[target.Machine], proto.Session{SessionID: side.Session, Assistant: true, Status: proto.StatusOffline, Agent: "codex"})
	h.mu.Unlock()
	s.userSpoke(caller.Ref.Session)
	sideView := sendA2AToolView(t, s, ctx, caller.Ref, map[string]any{"machine_id": side.Machine, "session_id": side.Session, "message_id": "wake-side-1", "text": "Check the side conversation."})
	sideTask, err := decodeA2A(st.A2AGet(ctx, sideView.ID))
	if err != nil || s.a2aProcess(ctx, st, cfg, sideTask) != nil {
		t.Fatalf("side wake failed: %v", err)
	}
	waitTaskWorking(t, ctx, st, sideView.ID, "non-main idle assistant conversation to be woken")
}

func TestA2AWakeDoesNotInterruptActiveOwnerTurn(t *testing.T) {
	s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
	ctx := t.Context()
	s.userSpoke(target.Session)
	view := sendA2AToolView(t, s, ctx, caller.Ref, map[string]any{"machine_id": target.Machine, "session_id": target.Session, "message_id": "owner-turn-req-1", "text": "Wait until the owner's turn finishes."})
	if !strings.Contains(view.WaitingReason, "owner's active turn") {
		t.Fatalf("waiting_reason = %q, want owner's active turn", view.WaitingReason)
	}
	task := processMemA2A(t, s, st, cfg, view.ID)
	if len(h.sentCalls()) != 0 || task.State != a2aSubmitted || task.Events[0].Delivery != a2aQueued {
		t.Fatalf("A2A woke/delivered during armed owner turn: calls=%d task=%+v", len(h.sentCalls()), task)
	}
	workingRow := proto.Session{SessionID: target.Session, Assistant: true, Status: proto.StatusWorking, Agent: "claude"}
	h.mu.Lock()
	h.sessions[target.Machine][0] = workingRow
	h.mu.Unlock()
	s.ownerRoundsSeen([]proto.Session{workingRow})
	task = processMemA2A(t, s, st, cfg, view.ID)
	if len(h.sentCalls()) != 0 || task.State != a2aSubmitted {
		t.Fatalf("A2A interjected into running owner turn: calls=%d task=%+v", len(h.sentCalls()), task)
	}
	doneRow := proto.Session{SessionID: target.Session, Assistant: true, Status: proto.StatusDone, Agent: "claude"}
	h.mu.Lock()
	h.sessions[target.Machine][0] = doneRow
	h.mu.Unlock()
	s.ownerRoundsSeen([]proto.Session{doneRow})
	task = processMemA2A(t, s, st, cfg, view.ID)
	if len(h.sentCalls()) != 1 || task.State != a2aWorking || task.Events[0].Delivery != a2aDelivered {
		t.Fatalf("A2A did not deliver after owner turn finished: calls=%d task=%+v", len(h.sentCalls()), task)
	}
}

func TestA2AWakeCoalescingMergesConcurrentAndBurstWakes(t *testing.T) {
	t.Run("in-flight wake coalesces a second task targeting the same offline assistant", func(t *testing.T) {
		s, baseHub, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		baseHub.entered, baseHub.release, baseHub.blockOn = make(chan struct{}), make(chan struct{}), 1
		ctx := t.Context()

		// Task 1: new request from caller to idle-released target.
		t1, err := s.a2aStart(ctx, st, cfg, caller, target, "coalesce-1", "", "First wake request.", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Task 2: a separate task where target is the source awaiting a returning result wake.
		// Both target the same offline assistant conversation concurrently.
		t2 := &a2aTask{
			A2ARow: db.A2ARow{
				ID:            "task-returning-status",
				Owner:         a2aSessionCaller(target).Owner,
				Request:       "ret-req-1",
				Context:       "ctx-ret-1",
				TargetMachine: caller.Ref.Machine,
				TargetSession: caller.Ref.Session,
				SourceMachine: target.Machine,
				SourceSession: target.Session,
				State:         a2aComplete,
			},
			TaskBody: a2aBody{
				Wake: true,
				Events: []a2aEvent{
					{Seq: 1, ID: "ret-req-1", Kind: "message", Text: "Earlier task.", State: a2aSubmitted, Delivery: a2aDelivered, At: time.Now().UTC()},
					{Seq: 2, ID: "ret-done-1", Kind: "status", Text: "Result ready.", State: a2aComplete, Delivery: a2aQueued, At: time.Now().UTC()},
				},
			},
		}
		t2.Body, _ = json.Marshal(t2.TaskBody)
		if _, err := st.A2ACreate(ctx, t2.A2ARow); err != nil {
			t.Fatal(err)
		}

		if err := s.a2aProcess(ctx, st, cfg, t1); err != nil {
			t.Fatal(err)
		}
		select {
		case <-baseHub.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("first wake did not reach node")
		}
		got2 := processMemA2A(t, s, st, cfg, t2.ID)
		if got2.Events[1].Delivery != a2aQueued || got2.Events[1].DeliveryReason != a2aWakeCoalescedWaitingReason || len(baseHub.sentCalls()) != 0 {
			t.Fatalf("second concurrent wake was not coalesced: calls=%d ev=%+v", len(baseHub.sentCalls()), got2.Events[1])
		}
		close(baseHub.release)
		waitFor(t, "first wake completes", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, t1.ID))
			return err == nil && cur != nil && cur.State == a2aWorking && len(baseHub.sentCalls()) == 1
		})
		baseHub.mu.Lock()
		baseHub.sessions[target.Machine][0].Status = proto.StatusDone
		baseHub.mu.Unlock()
		got2 = processMemA2A(t, s, st, cfg, t2.ID)
		if got2.Events[1].Delivery != a2aDelivered || len(baseHub.sentCalls()) != 2 {
			t.Fatalf("coalesced task did not deliver once target came online: calls=%d ev=%+v", len(baseHub.sentCalls()), got2.Events[1])
		}
		var secondParams struct {
			Wake bool `json:"a2a_wake_on_send"`
		}
		if err := json.Unmarshal(baseHub.sentCalls()[1].Params, &secondParams); err != nil || secondParams.Wake {
			t.Fatalf("second delivery sent a2a_wake_on_send=true after target was live (%v)", err)
		}
	})
	t.Run("burst window coalesces repeated offline wake attempts and FIFO queues second request", func(t *testing.T) {
		database := managerDB(t)
		f := newFakeHub()
		h := &a2aTestHub{fakeHub: f}
		cfg := assistantwire.A2AConfig{Machines: []string{"mac", "box"}, PublicURL: "https://persona.example.com"}
		f.hello.Agents.A2A = cfg
		f.hello.Assistant.MachineID, f.hello.Assistant.Machines = "mac", []string{"mac"}
		callerRef := a2aRef{"box", "agent-0001"}
		caller := a2aSessionCaller(callerRef)
		target := a2aRef{"mac", "main-0001"}
		f.sessions[callerRef.Machine] = []proto.Session{{SessionID: callerRef.Session, Status: proto.StatusWorking, Agent: "codex"}}
		f.sessions[target.Machine] = []proto.Session{{SessionID: target.Session, Assistant: true, Status: proto.StatusOffline, Agent: "claude"}}
		s := New(Options{Hub: h, Store: func() Store { return database }, Logf: testLogf(t)})
		setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = target.Machine, target.Session })
		st := database
		now, mu := a2aVirtualClock(s, time.Now().UTC())
		ctx := t.Context()
		t1 := startAndProcessA2A(t, s, ctx, st, cfg, caller, target, "burst-1", "First burst request.", false)
		waitFor(t, "first burst wake delivered", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, t1.ID))
			return err == nil && cur != nil && cur.State == a2aWorking && len(h.sentCalls()) == 1
		})
		caller2 := a2aRef{"box", "agent-0002"}
		h.mu.Lock()
		h.sessions["box"] = append(h.sessions["box"], proto.Session{SessionID: caller2.Session, Status: proto.StatusWorking, Agent: "codex"})
		h.mu.Unlock()
		t2, err := s.a2aStart(ctx, st, cfg, a2aSessionCaller(caller2), target, "burst-2", "", "Second burst request.", false, nil)
		if err != nil || t2.State != a2aQueued || !strings.Contains(t2.View().WaitingReason, "FIFO") || !strings.Contains(t2.View().WaitingReason, "wake") {
			t.Fatalf("second task = %+v err=%v", t2, err)
		}
		advanceClock(now, mu, 5*time.Second)
		reportA2A(t, s, ctx, st, cfg, target, t1.ID, "burst-1-done", a2aComplete, "Done.")
		got2 := a2aProcessOne(t, s, st, cfg, t2.ID)
		if got2.State != a2aSubmitted || len(h.sentCalls()) != 1 || got2.Events[0].Delivery != a2aQueued || got2.Events[0].DeliveryReason != a2aWakeCoalescedWaitingReason {
			t.Fatalf("second wake was not coalesced within burst window: state=%s calls=%d ev=%+v", got2.State, len(h.sentCalls()), got2.Events[0])
		}
		advanceClock(now, mu, a2aWakeCoalesceWindow)
		if err := s.a2aProcess(ctx, st, cfg, got2); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "second task wakes after coalesce window", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, t2.ID))
			return err == nil && cur != nil && cur.State == a2aWorking && len(h.sentCalls()) == 2
		})
	})
}

func TestA2AWakeFrequencyCapRefusesWithTruthfulReason(t *testing.T) {
	s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
	now, mu := a2aVirtualClock(s, time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC))
	ctx := t.Context()

	for i := range a2aWakeTargetMax {
		s.userSpoke(caller.Ref.Session)
		task := startAndProcessA2A(t, s, ctx, st, cfg, caller, target, fmt.Sprintf("rate-req-%d", i+1), fmt.Sprintf("Wake %d", i+1), false)
		waitTaskWorking(t, ctx, st, task.ID, fmt.Sprintf("wake %d delivered", i+1))
		reportA2A(t, s, ctx, st, cfg, target, task.ID, fmt.Sprintf("rate-done-%d", i+1), a2aComplete, "ok")
		advanceClock(now, mu, a2aWakeCoalesceWindow+time.Second)
	}
	s.userSpoke(caller.Ref.Session)
	overArgs, _ := json.Marshal(map[string]any{"machine_id": target.Machine, "session_id": target.Session, "message_id": "rate-over", "text": "This should hit the wake rate cap."})
	res := s.a2aTool(ctx, caller.Ref, "a2a_send", overArgs)
	if !res.IsError || !strings.Contains(resultText(res), "wake rate limit") {
		t.Fatalf("over-cap a2a_send = %q (err=%v), want wake rate limit refusal", resultText(res), res.IsError)
	}
	h.mu.Lock()
	h.sessions[target.Machine][0].Status = proto.StatusIdle
	h.mu.Unlock()
	liveTask, err := s.a2aStart(ctx, st, cfg, caller, target, "rate-live-ok", "", "Live send needs no wake.", false, nil)
	if err != nil {
		t.Fatalf("live send was blocked by wake rate cap: %v", err)
	}
	h.mu.Lock()
	h.sessions[target.Machine][0].Status = proto.StatusOffline
	h.mu.Unlock()
	beforeCalls := len(h.sentCalls())
	liveTask = processMemA2A(t, s, st, cfg, liveTask.ID)
	if len(h.sentCalls()) != beforeCalls || liveTask.Events[0].Delivery != a2aQueued || !strings.Contains(liveTask.View().WaitingReason, "wake rate limit") {
		t.Fatalf("delivery did not suppress wake or report rate limit: calls=%d->%d view=%+v", beforeCalls, len(h.sentCalls()), liveTask.View())
	}
	advanceClock(now, mu, a2aWakeRateWindow+time.Second)
	if err := s.a2aProcess(ctx, st, cfg, liveTask); err != nil {
		t.Fatal(err)
	}
	waitTaskWorking(t, ctx, st, liveTask.ID, "wake succeeds after rate window resets")
	t.Run("per-sender wake cap across multiple idle-released targets", func(t *testing.T) {
		s, h, st, cfg, caller, _ := a2aAssistantWakeFixture(t)
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 2, 11, 30, 0, 0, time.UTC))
		ctx := t.Context()
		oldSenderMax := s.a2aWakes.SenderMax
		s.a2aWakes.SenderMax = 2
		t.Cleanup(func() { s.a2aWakes.SenderMax = oldSenderMax })
		h.mu.Lock()
		h.sessions["mac"] = []proto.Session{
			{SessionID: "asst-1", Assistant: true, Status: proto.StatusOffline, Agent: "claude"},
			{SessionID: "asst-2", Assistant: true, Status: proto.StatusOffline, Agent: "claude"},
			{SessionID: "asst-3", Assistant: true, Status: proto.StatusOffline, Agent: "claude"},
		}
		h.mu.Unlock()
		for i, sid := range []string{"asst-1", "asst-2"} {
			s.userSpoke(caller.Ref.Session)
			tk := startAndProcessA2A(t, s, ctx, st, cfg, caller, a2aRef{"mac", sid}, fmt.Sprintf("sender-cap-%d", i+1), "Wake.", false)
			waitTaskWorking(t, ctx, st, tk.ID, "wake "+sid)
			advanceClock(now, mu, a2aWakeCoalesceWindow+time.Second)
		}
		s.userSpoke(caller.Ref.Session)
		if _, err := s.a2aStart(ctx, st, cfg, caller, a2aRef{"mac", "asst-3"}, "sender-cap-over", "", "Third target.", false, nil); !errors.Is(err, errA2AUnavailable) || !strings.Contains(err.Error(), "this sender already reached the wake rate limit") {
			t.Fatalf("per-sender wake cap err = %v, want sender wake rate limit refusal", err)
		}
	})
}

func TestA2APingPongHopAndRoundTripLimitsPreventWakeLoops(t *testing.T) {
	t.Run("peer a2a_send ping-pong is cut at relayMaxHops and reset by userSpoke", func(t *testing.T) {
		s, h, st, cfg, caller, _ := a2aAssistantWakeFixture(t)
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC))
		ctx := t.Context()

		// Use a non-main assistant conversation so both sides obey relayMaxHops.
		side := a2aRef{"mac", "side-0001"}
		h.mu.Lock()
		h.sessions["mac"] = append(h.sessions["mac"], proto.Session{
			SessionID: side.Session, Assistant: true, Status: proto.StatusOffline, Agent: "claude",
		})
		h.sessions["box"][0].Status = proto.StatusIdle
		h.mu.Unlock()

		// 3 full exchanges (caller -> side -> caller -> side -> caller -> side = 6 messages, hops 1,1,2,2,3,3).
		for i := range 2 * relayMaxHops {
			from, to := caller.Ref, side
			if i%2 == 1 {
				from, to = side, caller.Ref
			}
			task := startAndProcessA2A(t, s, ctx, st, cfg, a2aSessionCaller(from), to, fmt.Sprintf("pp-%d", i), fmt.Sprintf("Ping %d", i), false)
			waitTaskWorking(t, ctx, st, task.ID, fmt.Sprintf("step %d delivered", i+1))
			reportA2A(t, s, ctx, st, cfg, to, task.ID, fmt.Sprintf("pp-done-%d", i), a2aComplete, "done")
			advanceClock(now, mu, a2aWakeCoalesceWindow+time.Second)
		}
		rawArgs, _ := json.Marshal(map[string]any{"machine_id": side.Machine, "session_id": side.Session, "message_id": "pp-cut", "text": "One hop too many."})
		res := s.a2aTool(ctx, caller.Ref, "a2a_send", rawArgs)
		if !res.IsError || !strings.Contains(resultText(res), fmt.Sprintf("hop %d", relayMaxHops+1)) {
			t.Fatalf("hop 4 was not cut: %q (err=%v)", resultText(res), res.IsError)
		}
		s.userSpoke(caller.Ref.Session)
		if res := s.a2aTool(ctx, caller.Ref, "a2a_send", rawArgs); res.IsError {
			t.Fatalf("send after userSpoke was still refused: %s", resultText(res))
		}
	})
	t.Run("a2a_send plus wake-on-report loop is cut at relayMaxHops", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 2, 13, 0, 0, 0, time.UTC))
		ctx := t.Context()
		h.mu.Lock()
		h.sessions[caller.Ref.Machine][0].Status = proto.StatusIdle
		h.mu.Unlock()
		for i := range relayMaxHops {
			task := startAndProcessA2A(t, s, ctx, st, cfg, caller, target, fmt.Sprintf("loop-%d", i), fmt.Sprintf("Loop %d", i), true)
			waitTaskWorking(t, ctx, st, task.ID, fmt.Sprintf("round %d request delivered", i+1))
			reportA2A(t, s, ctx, st, cfg, target, task.ID, fmt.Sprintf("loop-done-%d", i), a2aComplete, "Reply wakes caller.")
			if got := processMemA2A(t, s, st, cfg, task.ID); got.Events[len(got.Events)-1].Delivery != a2aDelivered {
				t.Fatalf("round %d reply not delivered: %+v", i+1, got.Events[len(got.Events)-1])
			}
			advanceClock(now, mu, a2aWakeCoalesceWindow+time.Second)
		}
		if _, err := s.a2aStart(ctx, st, cfg, caller, target, "loop-cut", "", "Should stop.", true, nil); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("hop %d", relayMaxHops+1)) {
			t.Fatalf("wake-on-report loop was not cut at hop 4: %v", err)
		}
	})
	t.Run("main conversation ping-pong is cut by relayRoundsMax", func(t *testing.T) {
		s, h, st, cfg, caller, mainTarget := a2aAssistantWakeFixture(t)
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC))
		ctx := t.Context()
		h.mu.Lock()
		h.sessions[mainTarget.Machine][0].Status = proto.StatusIdle
		h.sessions[caller.Ref.Machine][0].Status = proto.StatusIdle
		h.mu.Unlock()
		var cutErr error
		sent := 0
		for i := range 30 {
			from, to := mainTarget, caller.Ref
			if i%2 == 1 {
				from, to = caller.Ref, mainTarget
				s.relays.mu.Lock()
				delete(s.relays.st.Hops, caller.Ref.Session)
				s.relays.mu.Unlock()
			}
			task, err := s.a2aStart(ctx, st, cfg, a2aSessionCaller(from), to, fmt.Sprintf("rt-%d", i), "", fmt.Sprintf("Round %d", i), false, nil)
			if err != nil {
				cutErr = err
				break
			}
			sent++
			task = processMemA2A(t, s, st, cfg, task.ID)
			reportA2A(t, s, ctx, st, cfg, to, task.ID, fmt.Sprintf("rt-done-%d", i), a2aComplete, "done")
			advanceClock(now, mu, time.Second)
		}
		if cutErr == nil || !strings.Contains(cutErr.Error(), "back and forth") {
			t.Fatalf("main ping-pong was not cut by round trips: sent=%d err=%v", sent, cutErr)
		}
	})

	t.Run("a2a_send shares hop chain with conversation_send", func(t *testing.T) {
		s, h, st, cfg, caller, _ := a2aAssistantWakeFixture(t)
		ctx := t.Context()

		sideB := a2aRef{"mac", "side-b"}
		sideC := a2aRef{"mac", "side-c"}
		sideD := a2aRef{"mac", "side-d"}
		h.mu.Lock()
		h.sessions["mac"] = append(h.sessions["mac"],
			proto.Session{SessionID: sideB.Session, Assistant: true, Status: proto.StatusOffline, Agent: "claude"},
			proto.Session{SessionID: sideC.Session, Assistant: true, Status: proto.StatusIdle, Agent: "claude"},
			proto.Session{SessionID: sideD.Session, Assistant: true, Status: proto.StatusIdle, Agent: "claude"},
		)
		h.sessions[caller.Ref.Machine][0].Status = proto.StatusIdle
		h.mu.Unlock()

		// Hop 1: caller -> sideB via a2a_send (wakes idle-released sideB).
		t1, err := s.a2aStart(ctx, st, cfg, caller, sideB, "chain-1", "", "Hop 1.", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.a2aProcess(ctx, st, cfg, t1); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "hop 1 delivered", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, t1.ID))
			return err == nil && cur != nil && cur.State == a2aWorking
		})

		// Hop 2 & 3: sideB -> sideC -> sideD via conversation_send (relayAllowed + relayDelivered).
		hop2, ans2, err := s.relayAllowed(sideB.Session, sideC.Session, time.Now())
		if err != nil || hop2 != 2 || ans2 {
			t.Fatalf("hop 2 = (%d, %v, %v), want (2, false, nil)", hop2, ans2, err)
		}
		s.relayDelivered(ctx, sideC.Session, relayMsg{From: sideB.Session, Tool: "conversation_send", Hop: hop2, At: time.Now().UTC()})
		hop3, ans3, err := s.relayAllowed(sideC.Session, sideD.Session, time.Now())
		if err != nil || hop3 != 3 || ans3 {
			t.Fatalf("hop 3 = (%d, %v, %v), want (3, false, nil)", hop3, ans3, err)
		}
		s.relayDelivered(ctx, sideD.Session, relayMsg{From: sideC.Session, Tool: "conversation_send", Hop: hop3, At: time.Now().UTC()})

		// Hop 4: sideD -> caller via a2a_send must be cut!
		if _, err := s.a2aStart(ctx, st, cfg, a2aSessionCaller(sideD), caller.Ref, "chain-4", "", "Hop 4.", false, nil); !errors.Is(err, errA2AUnavailable) || !strings.Contains(err.Error(), "hop 4") {
			t.Fatalf("shared hop 4 err = %v, want hop 4 refusal", err)
		}
	})
}

func TestA2ATruthfulReasonsWhenUnableToWake(t *testing.T) {
	t.Run("deleted session returns truthful error wrapping errA2AUnavailable", func(t *testing.T) {
		s, _, st, cfg, caller, target := a2aFixture(t)
		ctx := t.Context()
		tombstone, err := json.Marshal(deletedConversation{Machine: target.Machine, ID: target.Session, At: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.PutConversationDeletion(ctx, target.Machine, target.Session, tombstone); err != nil {
			t.Fatal(err)
		}

		_, err = s.a2aStart(ctx, st, cfg, caller, target, "del-1", "", "Hello?", false, nil)
		if !errors.Is(err, errA2AUnavailable) || !strings.Contains(err.Error(), "deleted") {
			t.Fatalf("deleted target err = %v, want errA2AUnavailable mentioning deleted", err)
		}
	})

	t.Run("archived session returns truthful error wrapping errA2AUnavailable", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		ctx := t.Context()
		h.mu.Lock()
		h.sessions[target.Machine][0].Archived = true
		h.mu.Unlock()

		_, err := s.a2aStart(ctx, st, cfg, caller, target, "arch-1", "", "Hello?", false, nil)
		if !errors.Is(err, errA2AUnavailable) || !strings.Contains(err.Error(), "archived") {
			t.Fatalf("archived target err = %v, want errA2AUnavailable mentioning archived", err)
		}
	})

	t.Run("offline computer without cached session returns truthful error", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		ctx := t.Context()
		h.mu.Lock()
		h.down = map[string]bool{target.Machine: true}
		h.sessions[target.Machine] = nil
		h.mu.Unlock()

		_, err := s.a2aStart(ctx, st, cfg, caller, target, "off-miss-1", "", "Hello?", false, nil)
		if !errors.Is(err, errA2AUnavailable) || !strings.Contains(err.Error(), "computer is offline") {
			t.Fatalf("offline computer err = %v, want errA2AUnavailable mentioning computer is offline", err)
		}

		// Also when sessions.list returns ErrOffline directly (even if devices.list hasn't caught up yet).
		h.mu.Lock()
		h.down = nil
		h.sessionsFail = map[string]int{target.Machine: 1}
		h.mu.Unlock()
		_, err = s.a2aStart(ctx, st, cfg, caller, target, "off-rpc-1", "", "Hello?", false, nil)
		if !errors.Is(err, errA2AUnavailable) || !strings.Contains(err.Error(), "computer is offline") {
			t.Fatalf("sessions.list offline err = %v, want errA2AUnavailable mentioning computer is offline", err)
		}
	})

	t.Run("offline computer with cached session returns truthful waiting_reason and JSON-RPC metadata", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		ctx := t.Context()
		h.mu.Lock()
		h.down = map[string]bool{target.Machine: true}
		h.mu.Unlock()

		view := sendA2AToolView(t, s, ctx, caller.Ref, map[string]any{"machine_id": target.Machine, "session_id": target.Session, "message_id": "off-cached-1", "text": "Check when back."})
		if !view.Disconnected || !strings.Contains(view.WaitingReason, "receiving computer is offline") {
			t.Fatalf("offline computer view = %+v, want Disconnected=true and truthful waiting_reason", view)
		}

		// JSON-RPC also surfaces personaWaitingReason immediately.
		path := "/api/v1/a2a/" + target.Machine + "/" + target.Session + "/rpc"
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"configuration":{"returnImmediately":true},"message":{"messageId":"rpc-off-1","role":"ROLE_USER","parts":[{"text":"Ping offline."}]}}}`))
		req.Header.Set("A2A-Version", "1.0")
		req.Header.Set(extwire.HeaderDevice, "ext-client")
		req.Header.Set(extwire.HeaderRole, "scoped")
		req.Header.Set(extwire.HeaderScopes, assistantwire.ScopeA2A)
		w := httptest.NewRecorder()
		s.ServeSocket(w, req)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "receiving computer is offline") {
			t.Fatalf("JSON-RPC offline response (%d): %s", w.Code, w.Body.String())
		}

		// Once the computer reconnects, the offline reason clears and the idle-released assistant wakes.
		h.mu.Lock()
		h.down = nil
		h.mu.Unlock()
		task, err := decodeA2A(st.A2AGet(ctx, view.ID))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.a2aProcess(ctx, st, cfg, task); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "reconnected computer wakes idle-released assistant", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, view.ID))
			return err == nil && cur != nil && cur.State == a2aWorking && !cur.Disconnected
		})
	})

	t.Run("user-stopped assistant and non-assistant offline peer report truthful reasons and do not wake", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		ctx := t.Context()
		h.mu.Lock()
		h.sessions[target.Machine][0].Capabilities = &proto.SessionCapabilities{Send: true, StopCause: proto.StopUser}
		h.mu.Unlock()
		stoppedTask, err := s.a2aStart(ctx, st, cfg, caller, target, "stopped-asst-1", "", "Do not wake.", false, nil)
		if err != nil || !strings.Contains(stoppedTask.View().WaitingReason, "stopped and cannot be woken automatically") {
			t.Fatalf("user-stopped assistant = %+v (%v)", stoppedTask, err)
		}
		stoppedTask = processMemA2A(t, s, st, cfg, stoppedTask.ID)
		if len(h.sentCalls()) != 0 || stoppedTask.Events[0].Delivery != a2aQueued {
			t.Fatalf("user-stopped assistant was woken: calls=%d task=%+v", len(h.sentCalls()), stoppedTask)
		}
		headlessStopped := a2aRef{target.Machine, "headless-stopped-1"}
		h.mu.Lock()
		h.sessions[target.Machine] = append(h.sessions[target.Machine], proto.Session{SessionID: headlessStopped.Session, Assistant: true, Status: proto.StatusOffline, Agent: "claude"})
		h.sendErr = &rpc.Error{Code: proto.CodeAgentStopped, Message: "stopped"}
		h.mu.Unlock()
		hsTask := startAndProcessA2A(t, s, ctx, st, cfg, caller, headlessStopped, "headless-stop-1", "Try wake.", false)
		waitFor(t, "node CodeAgentStopped records truthful waiting reason", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, hsTask.ID))
			return err == nil && cur != nil && cur.Events[0].Delivery == a2aQueued && strings.Contains(cur.Events[0].DeliveryReason, "stopped and cannot be woken automatically")
		})
		h.mu.Lock()
		h.sendErr = nil
		h.mu.Unlock()
		peer := a2aRef{"box", "peer-offline-1"}
		h.mu.Lock()
		h.sessions["box"] = append(h.sessions["box"], proto.Session{SessionID: peer.Session, Assistant: false, Status: proto.StatusOffline, Agent: "codex", SourceKind: proto.SourceRuntime, Capabilities: &proto.SessionCapabilities{Send: true, Read: true}})
		h.mu.Unlock()
		beforeCalls := len(h.sentCalls())
		peerTask, err := s.a2aStart(ctx, st, cfg, caller, peer, "peer-off-1", "", "Do not wake non-assistant.", false, nil)
		if err != nil || !strings.Contains(peerTask.View().WaitingReason, "only wake idle-released assistant conversations") {
			t.Fatalf("non-assistant offline = %+v (%v)", peerTask, err)
		}
		peerTask = processMemA2A(t, s, st, cfg, peerTask.ID)
		if len(h.sentCalls()) != beforeCalls || peerTask.Events[0].Delivery != a2aQueued {
			t.Fatalf("non-assistant offline peer was woken: calls=%d->%d task=%+v", beforeCalls, len(h.sentCalls()), peerTask)
		}
	})

	t.Run("reply via task_id wakes idle-released assistant and reports offline or rate-capped state truthfully", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 2, 13, 0, 0, 0, time.UTC))
		ctx := t.Context()

		// Start live, deliver, then target asks a question and gets idle-released.
		h.mu.Lock()
		h.sessions[target.Machine][0].Status = proto.StatusIdle
		h.mu.Unlock()
		tk, err := s.a2aStart(ctx, st, cfg, caller, target, "cont-1", "", "Check config.", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		tk = processMemA2A(t, s, st, cfg, tk.ID)
		if tk.State != a2aWorking {
			t.Fatalf("initial state = %s, want working", tk.State)
		}
		if _, err := s.a2aMutate(ctx, st, cfg, a2aSessionCaller(target), tk.ID, func(cur *a2aTask) (bool, error) {
			return a2aReport(cur, target, "cont-ask-1", a2aInput, "Which environment?")
		}); err != nil {
			t.Fatal(err)
		}

		// Target is now idle-released and its computer is offline: replying surfaces offline reason.
		h.mu.Lock()
		h.sessions[target.Machine][0].Status = proto.StatusOffline
		h.down = map[string]bool{target.Machine: true}
		h.mu.Unlock()
		view := sendA2AToolView(t, s, ctx, caller.Ref, map[string]any{"task_id": tk.ID, "message_id": "cont-ans-1", "text": "Production."})
		if !view.Disconnected || !strings.Contains(view.WaitingReason, "receiving computer is offline") {
			t.Fatalf("continue offline view = %+v, want Disconnected=true and offline waiting_reason", view)
		}
		h.mu.Lock()
		h.down = nil
		h.mu.Unlock()
		cur, err := decodeA2A(st.A2AGet(ctx, tk.ID))
		if err != nil || s.a2aProcess(ctx, st, cfg, cur) != nil {
			t.Fatal(err)
		}
		waitFor(t, "idle-released assistant woken for task_id answer", func() bool {
			got, err := decodeA2A(st.A2AGet(ctx, tk.ID))
			return err == nil && got != nil && got.State == a2aWorking && len(h.sentCalls()) == 2
		})
		advanceClock(now, mu, a2aWakeCoalesceWindow+time.Second)
	})
}

func TestA2AUrgentPriorityInterruptAndQueueAlert(t *testing.T) {
	s, h, st, cfg, caller, mainRef := a2aAssistantWakeFixture(t)
	ctx := t.Context()
	base := time.Now().UTC().Truncate(time.Minute).Add(time.Minute) // events carry the real clock (a2aTask.append): start <1m ahead
	now, mu := a2aVirtualClock(s, base)
	h.mu.Lock()
	h.sessions[mainRef.Machine][0].Status = proto.StatusWorking
	h.sessions[caller.Ref.Machine][0].Status = proto.StatusIdle
	h.mu.Unlock()
	setCfg := func(c assistantwire.A2AConfig) {
		h.mu.Lock()
		h.hello.Agents.A2A = c
		h.mu.Unlock()
	}
	load := func(id string) *a2aTask { return processMemA2A(t, s, st, h.hello.Agents.A2A, id) }
	start := func(c assistantwire.A2AConfig, c2 a2aCaller, to a2aRef, id string, opts ...a2aSendOpts) *a2aTask {
		task, err := s.a2aStart(ctx, st, c, c2, to, id, "", "x "+id, true, nil, opts...)
		if err != nil {
			t.Fatal(err)
		}
		_ = s.a2aSave(ctx, st, task)
		return task
	}
	// 1. An ordinary non-main session cannot spoof owner_authorized or interrupt with urgent.
	for _, args := range []string{
		`{"machine_id":"%s","session_id":"%s","message_id":"bad-oa","text":"spoof","owner_authorized":true}`,
		`{"machine_id":"%s","session_id":"%s","message_id":"bad-int","text":"spoof","priority":"urgent","interrupt":true}`,
	} {
		if res := s.a2aTool(ctx, caller.Ref, "a2a_send", []byte(fmt.Sprintf(args, mainRef.Machine, mainRef.Session))); !res.IsError {
			t.Fatalf("expected authorization refusal for %s", args)
		}
	}
	// 2. Default off: an urgent request to a busy target stays queued and fires no alert.
	off := load(start(cfg, caller, mainRef, "off-u1", a2aSendOpts{Priority: "urgent"}).ID)
	if len(h.sentCalls()) != 0 || off.QueueAlerted {
		t.Fatalf("default-off fired delivery or alert: calls=%d alerted=%v", len(h.sentCalls()), off.QueueAlerted)
	}
	// 3. Opt-in 5-minute alert: silent at 4m, one alert at 5m delivered to the sender, none repeated at 8m.
	*now = base
	cfgAlert := cfg
	cfgAlert.QueueAlertMinutes = 5
	setCfg(cfgAlert)
	alert := start(cfgAlert, caller, mainRef, "alert-1")
	advanceClock(now, mu, 4*time.Minute)
	if alert = load(alert.ID); alert.QueueAlerted {
		t.Fatal("alerted before 5m threshold")
	}
	advanceClock(now, mu, time.Minute)
	if alert = load(alert.ID); !alert.QueueAlerted || alert.QueueAlertSeq == 0 {
		t.Fatalf("expected one-shot alert at 5m, got alerted=%v seq=%d", alert.QueueAlerted, alert.QueueAlertSeq)
	}
	alert = load(alert.ID)
	if len(h.sentCalls()) != 1 || h.sentCalls()[0].Device != caller.Ref.Machine || !strings.Contains(string(h.sentCalls()[0].Params), alert.ID) {
		t.Fatalf("alert not delivered to sender: calls=%+v", h.sentCalls())
	}
	advanceClock(now, mu, 3*time.Minute)
	if load(alert.ID); len(h.sentCalls()) != 1 {
		t.Fatalf("duplicate alert delivered: calls=%d", len(h.sentCalls()))
	}

	// 4. A receipt that lands first discards the still-pending alert.
	stale := &a2aTask{TaskBody: a2aBody{QueueAlertSeq: 2, Events: []a2aEvent{
		{Seq: 1, Kind: "message", Delivery: a2aDelivered}, {Seq: 2, Kind: "progress", Delivery: a2aQueued}}}}
	stale.DiscardStaleQueueAlert()
	if stale.Events[1].Delivery != a2aDiscarded {
		t.Fatalf("stale alert delivery = %q, want discarded", stale.Events[1].Delivery)
	}

	// 5. Opt-in interrupt: an active owner turn is protected without owner_authorized, and an owner-authorized
	// urgent from main propagates a2a_interrupt and interject_background.
	cfgInt := cfg
	cfgInt.PriorityQueue, cfgInt.UrgentInterrupt = true, true
	h.mu.Lock()
	h.hello.Agents.A2A = cfgInt
	h.sessions[mainRef.Machine] = append(h.sessions[mainRef.Machine], proto.Session{SessionID: "worker-busy", Assistant: true, Status: proto.StatusWorking, Agent: "agy"})
	h.mu.Unlock()
	worker := a2aRef{mainRef.Machine, "worker-busy"}
	s.relays.mu.Lock()
	s.relays.ownerSpokeLocked(worker.Session, *now)
	s.relays.mu.Unlock()
	before := len(h.sentCalls())
	load(start(cfgInt, a2aSessionCaller(mainRef), worker, "int-no-oa", a2aSendOpts{Priority: "p0", Interrupt: true}).ID)
	if len(h.sentCalls()) != before {
		t.Fatal("active owner turn was preempted without owner_authorized")
	}
	auth := start(cfgInt, a2aSessionCaller(mainRef), worker, "int-oa", a2aSendOpts{Priority: "urgent", OwnerAuthorized: true, Interrupt: true})
	auth.State = a2aSubmitted
	_ = s.a2aSave(ctx, st, auth)
	load(auth.ID)
	calls := h.sentCalls()
	last := string(calls[len(calls)-1].Params)
	if len(calls) != before+1 || !strings.Contains(last, `"a2a_interrupt":true`) || !strings.Contains(last, `"interject_background":true`) {
		t.Fatalf("owner-authorized urgent interrupt did not propagate interject: %+v", calls)
	}

	// 6. A queued urgent interrupt behind a working non-urgent task sends session.interrupt once.
	h.mu.Lock()
	h.sessions[mainRef.Machine] = append(h.sessions[mainRef.Machine], proto.Session{SessionID: "worker-q", Assistant: true, Status: proto.StatusWorking, Agent: "claude"})
	h.mu.Unlock()
	wq := a2aRef{mainRef.Machine, "worker-q"}
	norm := start(cfgInt, caller, wq, "norm-work")
	norm.State = a2aWorking
	_ = s.a2aSave(ctx, st, norm)
	urg, err := s.a2aStart(ctx, st, cfgInt, a2aSessionCaller(mainRef), wq, "urg-q", "", "preempt queued", false, nil, a2aSendOpts{Priority: "p0", Interrupt: true})
	if err != nil || urg.State != a2aQueued {
		t.Fatalf("queued urgent task = %+v (%v)", urg, err)
	}
	urg = load(urg.ID)
	if urg.PreemptedAt.IsZero() || urg.Events[0].DeliveryReason != a2aTurnInterruptedWaitingReason {
		t.Fatalf("expected queued preemption marker, got preempted=%v reason=%q", urg.PreemptedAt, urg.Events[0].DeliveryReason)
	}
	at := urg.PreemptedAt
	if load(urg.ID); !urg.PreemptedAt.Equal(at) {
		t.Fatalf("preemption repeated: %v -> %v", at, urg.PreemptedAt)
	}
}

func mustA2A(t *testing.T, ctx context.Context, st a2aStore, id string) *a2aTask {
	cur, err := decodeA2A(st.A2AGet(ctx, id))
	a2aMust(t, err)
	if cur == nil {
		t.Fatalf("load task %s: nil", id)
	}
	return cur
}

func a2aMust(t *testing.T, err error) {
	if err != nil {
		t.Fatal(err)
	}
}

func TestA2AColdHopCheckVerifiesLocalTerminalTurns(t *testing.T) {
	const deliveryID = proto.A2ADeliveryPrefix + "cold-1-2"
	longText := "Please continue with the next step and send the result back when it is ready."
	s, h, _, _, caller, target := a2aAssistantWakeFixture(t)
	ctx := t.Context()
	now := time.Now().UTC()
	s.userSpoke(caller.Ref.Session)
	seed := func() {
		s.relays.mu.Lock()
		s.relays.st.Hops[caller.Ref.Session] = relayHop{Hop: relayMaxHops, At: now, LastDeliveryID: deliveryID}
		s.relays.mu.Unlock()
	}
	seed()
	human := proto.Item{ID: "human-1", Role: "user", Kind: proto.KindText, Text: "ok", TS: now.Add(time.Second)}
	h.setItems(proto.Item{ID: "a2a", Role: "user", Kind: proto.KindText, ClientMsgID: deliveryID, Text: "report", TS: now}, human)
	if hop, _, err := s.a2aCheckHop(ctx, caller.Ref, target); err != nil || hop != 1 {
		t.Fatalf("verified short turn: hop=%d err=%v", hop, err)
	}
	seed()
	if _, _, err := s.a2aCheckHop(ctx, caller.Ref, target); err == nil || !strings.Contains(err.Error(), "hop 4") {
		t.Fatalf("same item replayed a reset: %v", err)
	}

	human.ID, human.Text = "human-2", longText
	matchSender := false
	h.answerNode(proto.MethodSessionsSenders, func(string, json.RawMessage) (any, error) {
		result := proto.SendersResult{Stats: proto.SendersStats{Complete: true}}
		if matchSender {
			result.Senders = []proto.SenderMatch{{Key: human.ID}}
		}
		return result, nil
	})
	h.setItems(proto.Item{ID: "a2a", Role: "user", Kind: proto.KindText, ClientMsgID: deliveryID, Text: "report", TS: now}, human)
	seed()
	if hop, _, err := s.a2aCheckHop(ctx, caller.Ref, target); err != nil || hop != 1 {
		t.Fatalf("verified long turn: hop=%d err=%v", hop, err)
	}
	matchSender = true
	human.ID = "human-3"
	seed()
	if _, _, err := s.a2aCheckHop(ctx, caller.Ref, target); err == nil || !strings.Contains(err.Error(), "hop 4") {
		t.Fatalf("an injected long turn cleared the hop: %v", err)
	}
}

func TestA2AFailedWakeCooldownPreservesTruthfulReason(t *testing.T) {
	t.Run("node no-delivery wake failure preserves waiting reason across immediate re-process and retries after cooldown", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
		ctx := t.Context()
		h.mu.Lock()
		h.sendErr = &rpc.Error{Code: proto.CodeAgentStopped, Message: "stopped"}
		h.mu.Unlock()
		tk, err := s.a2aStart(ctx, st, cfg, caller, target, "fail-cool-1", "", "Try wake.", false, nil)
		a2aMust(t, err)
		a2aMust(t, s.a2aProcess(ctx, st, cfg, tk))
		waitFor(t, "failed wake records stopped waiting reason and clears in-flight", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, tk.ID))
			return err == nil && cur != nil && cur.Events[0].Delivery == a2aQueued && !s.a2aWakes.IsInFlight(target)
		})
		cur := mustA2A(t, ctx, st, tk.ID)
		if cur.Events[0].DeliveryReason != a2aAssistantStoppedWaitingReason {
			t.Fatalf("initial failure reason = %q, want %q", cur.Events[0].DeliveryReason, a2aAssistantStoppedWaitingReason)
		}
		if s.a2aWakes.IsCoalesced(target, s.a2aWakes.Clock()) {
			t.Fatal("failed wake left target marked as coalesced/in-progress")
		}
		// Simulate a2aLoop waking immediately on s.a2aSignal() inside the cooldown window:
		// must NOT hot-loop a second RPC and must NOT overwrite DeliveryReason with "already in progress".
		a2aMust(t, s.a2aProcess(ctx, st, cfg, cur))
		if calls := len(h.sentCalls()); calls != 1 {
			t.Fatalf("sent calls during failure cooldown = %d, want 1", calls)
		}
		afterReprocess := mustA2A(t, ctx, st, tk.ID)
		if afterReprocess.Events[0].DeliveryReason != a2aAssistantStoppedWaitingReason {
			t.Fatalf("reason after immediate re-process = %q, want %q", afterReprocess.Events[0].DeliveryReason, a2aAssistantStoppedWaitingReason)
		}
		// A new request planned during the cooldown must also see the truthful failure reason.
		probe := a2aTask{A2ARow: db.A2ARow{Owner: caller.Owner, TargetMachine: target.Machine, TargetSession: target.Session}}
		sess := s.a2aDecorated(h.sessions[target.Machine][0])
		planned, _, err := s.a2aPlanDelivery(ctx, &probe, sess, s.a2aWakes.Clock())
		if err != nil {
			t.Fatalf("a2aPlanDelivery: %v", err)
		}
		if planned != a2aAssistantStoppedWaitingReason {
			t.Fatalf("a2aPlanDelivery during cooldown = %q, want %q", planned, a2aAssistantStoppedWaitingReason)
		}
		// Once cooldown expires and the node accepts wakes again, retry succeeds.
		h.mu.Lock()
		h.sendErr = nil
		h.mu.Unlock()
		advanceClock(now, mu, a2aWakeCoalesceWindow)
		a2aMust(t, s.a2aProcess(ctx, st, cfg, afterReprocess))
		waitFor(t, "retry wake after cooldown succeeds", func() bool {
			got, err := decodeA2A(st.A2AGet(ctx, tk.ID))
			return err == nil && got != nil && got.State == a2aWorking && got.Events[0].Delivery == a2aDelivered && len(h.sentCalls()) == 2
		})
	})
	t.Run("failed wake model load preserves model-config reason during cooldown and retries after cooldown", func(t *testing.T) {
		_, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		ctx := t.Context()
		// Corrupt assistant.model_picks before a fresh Service loads it so a2aAssistantWakeModel fails cleanly.
		a2aMust(t, st.PutSetting(ctx, models.ModelPicksKey, "not-a-map"))
		s := New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)})
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 9, 10, 5, 0, 0, time.UTC))
		tk, err := s.a2aStart(ctx, st, cfg, caller, target, "fail-model-1", "", "Wake with unreadable pick.", false, nil)
		a2aMust(t, err)
		a2aMust(t, s.a2aProcess(ctx, st, cfg, tk))
		cur := mustA2A(t, ctx, st, tk.ID)
		const wantReason = "The receiving assistant conversation's model configuration could not be loaded for wake; waiting for it to become live and idle."
		if cur.Events[0].DeliveryReason != wantReason {
			t.Fatalf("model failure reason = %q, want %q", cur.Events[0].DeliveryReason, wantReason)
		}
		// Re-process 1s later (inside cooldown): must preserve model failure reason and not claim wake in progress.
		advanceClock(now, mu, time.Second)
		a2aMust(t, s.a2aProcess(ctx, st, cfg, cur))
		cur = mustA2A(t, ctx, st, tk.ID)
		if cur.Events[0].DeliveryReason != wantReason {
			t.Fatalf("model failure reason after 1s tick = %q, want %q", cur.Events[0].DeliveryReason, wantReason)
		}
		// Fix model picks and advance past cooldown: wake succeeds.
		a2aMust(t, st.PutSetting(ctx, models.ModelPicksKey, map[string]models.ModelPick{}))
		advanceClock(now, mu, a2aWakeCoalesceWindow)
		a2aMust(t, s.a2aProcess(ctx, st, cfg, cur))
		waitFor(t, "retry wake after model fix succeeds", func() bool {
			got, err := decodeA2A(st.A2AGet(ctx, tk.ID))
			return err == nil && got != nil && got.State == a2aWorking && got.Events[0].Delivery == a2aDelivered && len(h.sentCalls()) == 1
		})
	})
	t.Run("aborted pre-launch a2aSave conflict does not install cooldown or claim wake in progress", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		_, _ = a2aVirtualClock(s, time.Date(2026, 12, 9, 10, 10, 0, 0, time.UTC))
		ctx := t.Context()
		tk, err := s.a2aStart(ctx, st, cfg, caller, target, "save-conflict-1", "", "Wake with stale rev.", false, nil)
		a2aMust(t, err)
		// Advance the stored revision so the stale copy hits errA2AConflict in a2aSave before launching the wake RPC.
		fresh := mustA2A(t, ctx, st, tk.ID)
		fresh.Events[0].WaitingSince = time.Now().UTC()
		a2aMust(t, s.a2aSave(ctx, st, fresh))
		stale := *tk
		stale.Events = append([]a2aEvent(nil), tk.Events...)
		stale.Events[0].WaitingSince = fresh.Events[0].WaitingSince
		if err := s.a2aProcess(ctx, st, cfg, &stale); !errors.Is(err, errA2AConflict) {
			t.Fatalf("stale a2aProcess err = %v, want errA2AConflict", err)
		}
		if len(h.sentCalls()) != 0 {
			t.Fatalf("aborted save sent %d wake calls, want 0", len(h.sentCalls()))
		}
		if s.a2aWakes.IsCoalesced(target, s.a2aWakes.Clock()) {
			t.Fatal("aborted save left target marked coalesced")
		}
		// Reloading and processing immediately (without advancing the clock) must launch the wake right away.
		reloaded := mustA2A(t, ctx, st, tk.ID)
		a2aMust(t, s.a2aProcess(ctx, st, cfg, reloaded))
		waitFor(t, "immediate retry after save conflict wakes assistant", func() bool {
			got, err := decodeA2A(st.A2AGet(ctx, tk.ID))
			return err == nil && got != nil && got.State == a2aWorking && got.Events[0].Delivery == a2aDelivered && len(h.sentCalls()) == 1
		})
	})
}
