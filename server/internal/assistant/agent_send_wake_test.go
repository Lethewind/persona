//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentSendReplyBatchWaitsForEveryTarget(t *testing.T) {
	s, f := newQuietService(t)
	s.stopSuperviseTimers()
	ctx, sentAt := t.Context(), time.Now().Add(-time.Minute)
	todo, err := s.createTodo(ctx, "Check the release", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, todo.ID, "conv1", nil, 0); err != nil {
		t.Fatal(err)
	}
	rows := []proto.Session{
		agentSendWakeSession("agent-a", "Auditor"),
		agentSendWakeSession("agent-b", "Builder"),
		agentSendWakeSession("agent-c", "Checker"),
	}
	for _, row := range rows {
		if err := s.linkTodoAgent(ctx, todo.ID, "box", row.SessionID, row.Title, row.Cwd, "codex"); err != nil {
			t.Fatal(err)
		}
		s.trackAgentSendReplyWait(ctx, "conv1", "box", row, sentAt)
	}
	for i, row := range rows {
		s.noteAgentSendReplyObserved("box", row, sentAt.Add(time.Second))
		if i < len(rows)-1 && len(pendingAgentSendWakes(s)) != 0 {
			t.Fatalf("a wake was queued after only %d replies", i+1)
		}
	}
	g := expectAgentSendWake(t, s, "conv1", todo.ID, "Auditor (box/agent-a): replied", "Builder (box/agent-b): replied", "Checker (box/agent-c): replied")
	if !g.userLevel() || !g.immediate() {
		t.Fatalf("reply wake did not bypass routine batching: %+v", g)
	}
	s.noteAgentSendReplyObserved("box", rows[2], sentAt.Add(time.Minute))
	if later := expectAgentSendWake(t, s, "conv1", todo.ID); later.Key != g.Key {
		t.Fatalf("repeated observation replaced %q with %q", g.Key, later.Key)
	}
	s.sendDigest(ctx)
	if got := sendsToConversation(f, "conv1"); len(got) != 1 || !strings.Contains(got[0], g.Detail) {
		t.Fatalf("sender got %q, want one wake with %q", got, g.Detail)
	}
}
func TestAgentSendReplyBurstRetractsWakeWhileSenderIsBusy(t *testing.T) {
	s, f := newQuietService(t)
	s.stopSuperviseTimers()
	ctx, sentAt := t.Context(), time.Now().Add(-time.Minute)
	first, second := agentSendWakeSession("agent-a", "Auditor"), agentSendWakeSession("agent-b", "Builder")
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusWorking})
	s.trackAgentSendReplyWait(ctx, "conv1", "box", first, sentAt)
	s.noteAgentSendReplyObserved("box", first, sentAt.Add(time.Second))
	old := expectAgentSendWake(t, s, "conv1", "", "Auditor")
	s.sendDigest(ctx)
	if got := s.queuedFor("conv1"); got != 0 {
		t.Fatalf("the incomplete burst left %d relays behind the sender's active turn", got)
	}
	expectAgentSendWake(t, s, "conv1", "", "Auditor")
	s.trackAgentSendReplyWait(ctx, "conv1", "box", second, sentAt.Add(2*time.Second))
	if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
		t.Fatalf("registering another target left the first wake pending: %+v", wakes)
	}
	s.signal(old)
	s.restoreDigest([]superviseSignal{old}, time.Time{}, time.Time{})
	if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
		t.Fatalf("a digest retry restored the superseded wake: %+v", wakes)
	}
	s.noteAgentSendReplyObserved("box", second, sentAt.Add(3*time.Second))
	if g := expectAgentSendWake(t, s, "conv1", "", "Auditor", "Builder"); g.Key == old.Key {
		t.Fatalf("the expanded burst reused wake key %q", old.Key)
	}
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusIdle})
	s.sendDigest(ctx)
	if got := sendsToConversation(f, "conv1"); len(got) != 1 || !strings.Contains(got[0], "Auditor") || !strings.Contains(got[0], "Builder") {
		t.Fatalf("sender got %q, want one wake for both targets", got)
	}
	// An identical result from a later send is a new wake, even within the semantic deduplication window.
	for _, seconds := range []time.Duration{4, 6} {
		s.trackAgentSendReplyWait(ctx, "conv1", "box", second, sentAt.Add(seconds*time.Second))
		s.noteAgentSendReplyObserved("box", second, sentAt.Add((seconds+1)*time.Second))
		g := expectAgentSendWake(t, s, "conv1", "", "Builder")
		if strings.Contains(g.Detail, "Auditor") {
			t.Fatalf("a delivered target carried into the next batch: %+v", g)
		}
		s.sendDigest(ctx)
	}
	if got := sendsToConversation(f, "conv1"); len(got) != 3 {
		t.Fatalf("sender got %d wakes, want one per completed burst: %q", len(got), got)
	}
}
func TestAgentSendReplyReconcilesFastTurns(t *testing.T) {
	for _, change := range []string{"revision", "update time", "working poll"} {
		t.Run(change, func(t *testing.T) {
			s, _ := newQuietService(t)
			s.stopSuperviseTimers()
			sentAt := time.Now()
			idle := agentSendWakeSession("agent-a", "Auditor")
			idle.UpdatedAt = sentAt.Add(-time.Second)
			s.trackAgentSendReplyWait(t.Context(), "conv1", "box", idle, sentAt)
			s.reconcileAgentSendReplyWaits("box", []proto.Session{idle}, sentAt.Add(time.Second))
			if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
				t.Fatalf("an unchanged idle row settled the reply: %+v", wakes)
			}
			stopped := idle
			switch change {
			case "revision":
				stopped.Rev++
			case "update time":
				stopped.UpdatedAt = sentAt.Add(time.Second)
			case "working poll":
				working := idle
				working.Status = proto.StatusWorking
				s.reconcileAgentSendReplyWaits("box", []proto.Session{working}, sentAt.Add(2*time.Second))
			}
			s.reconcileAgentSendReplyWaits("box", []proto.Session{stopped}, sentAt.Add(3*time.Second))
			expectAgentSendWake(t, s, "conv1", "", "Auditor (box/agent-a): replied")
		})
	}
}
func TestAgentSendReplyBatchSettlesUnavailableTargets(t *testing.T) {
	for _, missing := range []bool{false, true} {
		name := "offline row"
		if missing {
			name = "missing row"
		}
		t.Run(name, func(t *testing.T) {
			s, _ := newQuietService(t)
			s.stopSuperviseTimers()
			sentAt := time.Now()
			rows := []proto.Session{
				agentSendWakeSession("agent-a", "Auditor"), agentSendWakeSession("agent-b", "Builder"),
				agentSendWakeSession("agent-c", "Checker"), agentSendWakeSession("agent-d", "Deployer"),
			}
			for _, row := range rows {
				s.trackAgentSendReplyWait(t.Context(), "conv1", "box", row, sentAt)
			}
			rows[0].Rev++
			rows[1].Status, rows[1].PendingInteractions = proto.StatusBlocked, 1
			rows[2].Rev++
			rows[2].TurnError = "API Error: 503"
			rows[3].Status = proto.StatusOffline
			if missing {
				rows = rows[:3]
			}
			s.reconcileAgentSendReplyWaits("box", rows, sentAt.Add(agentSendOfflineGrace-time.Nanosecond))
			if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
				t.Fatalf("the offline grace had not elapsed: %+v", wakes)
			}
			s.reconcileAgentSendReplyWaits("box", rows, sentAt.Add(agentSendOfflineGrace))
			g := expectAgentSendWake(t, s, "conv1", "", "Auditor (box/agent-a): replied", "Builder (box/agent-b): needs_you",
				"Checker (box/agent-c): interrupted", "Deployer (box/agent-d): offline")
			if !g.AgentSendIncomplete {
				t.Fatal("a batch with offline, interrupted, and blocked targets claims they all replied")
			}
		})
	}
}
func TestAgentSendReplyWaitExpiresWithoutFleetEvents(t *testing.T) {
	s, _ := newQuietService(t)
	s.stopSuperviseTimers()
	sentAt := time.Now()
	row := agentSendWakeSession("agent-a", "Auditor")
	s.trackAgentSendReplyWait(t.Context(), "conv1", "box", row, sentAt)
	s.pruneExpiredAgentSendWaits(sentAt.Add(agentSendWaitTTL))
	s.noteAgentSendReplyObserved("box", row, sentAt.Add(agentSendWaitTTL+time.Second))
	if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
		t.Fatalf("an expired wait woke its sender: %+v", wakes)
	}
}
func TestAgentSendReplySweepUsesCachedOfflineRow(t *testing.T) {
	ft := newFleetTestNoStore(t)
	ft.s.stopSuperviseTimers()
	sentAt := time.Now()
	ft.d.mu.Lock()
	ft.d.machines["mac"].connected = sentAt
	ft.d.mu.Unlock()
	row := agentSendWakeSession("agent-a", "Auditor")
	ft.s.trackAgentSendReplyWait(t.Context(), "conv1", "mac", row, sentAt)
	row.Status = proto.StatusOffline
	ft.d.setSessions("mac", []proto.Session{row})
	ft.s.sweepAgentSendReplyWaits(sentAt.Add(agentSendOfflineGrace - time.Nanosecond))
	if wakes := pendingAgentSendWakes(ft.s); len(wakes) != 0 {
		t.Fatalf("the offline grace had not elapsed: %+v", wakes)
	}
	ft.s.sweepAgentSendReplyWaits(sentAt.Add(agentSendOfflineGrace))
	expectAgentSendWake(t, ft.s, "conv1", "", "Auditor (mac/agent-a): offline")
}
func TestAgentSendReplyWakeUsesInlineObservation(t *testing.T) {
	for _, state := range []string{"completed", "timeout"} {
		runBubble(t, state, func(t *testing.T) { // the inline wait's second passes on the bubble's clock
			f := newFakeHub() // newQuietService's, with no fake model: its server's listener would hold the bubble's clock
			f.ownModels, f.sessions["box"], f.settings = true, nil, &Settings{Timezone: "Asia/Shanghai"}
			s := newQuietServiceOnHub(t, f, nil, shortSuperviseTimings, Options{})
			s.stopSuperviseTimers()
			row := agentSendWakeSession("agent-a", "Auditor")
			f.setSessions("box", row)
			f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
				var p struct {
					InputID string `json:"client_msg_id"`
				}
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				if state == "completed" {
					at := time.Now()
					f.items = inlineItems(p.InputID, at)
					f.sessions["box"][0].UpdatedAt = at.Add(time.Second)
				}
				return map[string]bool{"ok": true}, nil
			})
			out, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
				"machine": "box", "session_id": row.SessionID, "text": "Check the release", "wait_seconds": 1,
			})
			if err != nil || !strings.Contains(out, `"state":"`+state+`"`) {
				t.Fatalf("agent_send = %q, %v, want inline %s", out, err, state)
			}
			s.noteAgentSendReplyObserved("box", row, time.Now())
			if state == "timeout" {
				expectAgentSendWake(t, s, "conv1", "", "Auditor")
			} else if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
				t.Fatalf("already observed inline, yet queued a wake: %+v", wakes)
			}
		})
	}
}
func TestAgentSendReplyWakeSkipsFailedSend(t *testing.T) {
	s, f := newQuietService(t)
	s.stopSuperviseTimers()
	row := agentSendWakeSession("agent-a", "Auditor")
	f.setSessions("box", row)
	wantErr := errors.New("node rejected the send")
	f.answerNode(DeviceSessionSend, func(string, json.RawMessage) (any, error) { return nil, wantErr })
	if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{"machine": "box", "session_id": row.SessionID, "text": "Check the release"}); err == nil || !strings.Contains(err.Error(), wantErr.Error()) {
		t.Fatalf("agent_send error = %v, want %v", err, wantErr)
	}
	s.noteAgentSendReplyObserved("box", row, time.Now())
	if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
		t.Fatalf("failed send left a reply wait: %+v", wakes)
	}
}
func TestAgentSendReplyWakeSkipsExitOnlyCommandsAndHandoffs(t *testing.T) {
	for _, command := range []string{"/exit", " /quit\n"} {
		t.Run(strings.TrimSpace(command), func(t *testing.T) {
			s, f := newQuietService(t)
			s.stopSuperviseTimers()
			row := agentSendWakeSession("agent-a", "Auditor")
			f.setSessions("box", row)
			if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{"machine": "box", "session_id": row.SessionID, "text": command}); err != nil {
				t.Fatal(err)
			}
			if got := sentToAgent(f); len(got) != 1 {
				t.Fatalf("command did not dispatch: %q", got)
			}
			s.noteAgentSendReplyObserved("box", row, time.Now())
			if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
				t.Fatalf("close command waited for a reply: %+v", wakes)
			}
		})
	}
	t.Run("handoff", func(t *testing.T) {
		s, f, origin, _, receiving := handoffTestTodos(t, nil)
		s.stopSuperviseTimers()
		receipt, err := sendHandoffTest(t, s, f, "conv1", origin.ID, receiving.ID, strings.Repeat("a", 40))
		if err != nil || receipt["todo_id"] != origin.ID {
			t.Fatalf("handoff not sent: %+v, %v", receipt, err)
		}
		s.noteAgentSendReplyObserved("box", proto.Session{SessionID: "receiver", Status: proto.StatusDone}, time.Now())
		if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
			t.Fatalf("handoff left an ordinary reply wait: %+v", wakes)
		}
	})
	if !agentwait.ShouldTrackReplyWake(exitText("/exit"), 1, nil) || !agentwait.ShouldTrackReplyWake(exitText("/EXIT"), 0, nil) ||
		!agentwait.ShouldTrackReplyWake(false, 0, &agentWaitResult{State: "unavailable"}) || agentwait.ShouldTrackReplyWake(false, 0, &agentWaitResult{State: "question"}) {
		t.Fatal("reply tracking disagrees with command or inline observation semantics")
	}
}
func TestAgentSendReplyDigestCoalescesWithTodoTurn(t *testing.T) {
	for _, kind := range []string{sigReview, sigIdle} {
		t.Run(kind, func(t *testing.T) {
			s, f := newQuietService(t)
			s.stopSuperviseTimers()
			ctx, at := t.Context(), time.Now().Add(-time.Minute)
			todo, err := s.createTodo(ctx, "Check the release", "", "conv1", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.superviseTodo(ctx, todo.ID, "conv1", nil, 0); err != nil {
				t.Fatal(err)
			}
			if kind == sigReview {
				if _, _, err := s.updateSupervision(ctx, todo.ID, func(v *Supervision) bool {
					v.State = reviewPending
					return true
				}); err != nil {
					t.Fatal(err)
				}
			}
			s.signal(superviseSignal{Todo: todo.ID, Kind: kind, Key: "turn-end", At: at})
			s.signal(superviseSignal{Todo: todo.ID, Kind: sigAgentSendReplies, Key: "task-wake", At: at, To: "conv1", Detail: "Same to-do reply"})
			s.signal(superviseSignal{Kind: sigAgentSendReplies, Key: "standalone-wake", At: at, To: "conv1", Detail: "Standalone reply"})
			s.sendDigest(ctx)
			got := sendsToConversation(f, "conv1")
			if len(got) != 1 || !strings.Contains(got[0], "signal="+kind) || strings.Count(got[0], "signal="+sigAgentSendReplies) != 1 ||
				strings.Contains(got[0], "Same to-do reply") || !strings.Contains(got[0], "Standalone reply") {
				t.Fatalf("recipient digest = %q, want the turn end and the standalone reply", got)
			}
		})
	}
}
func TestAgentSendReplyWakeFromToolThroughFleetToSendingSideConversation(t *testing.T) {
	e := newSupervisedEnv(t, false)
	e.s.stopSuperviseTimers()
	e.task("conv1", "conv1")
	now := time.Now()
	e.d.mu.Lock()
	e.d.machines["mac"].connected = now
	e.d.mu.Unlock()
	row := supAgentSession()
	row.Status, row.Rev, row.UpdatedAt = proto.StatusIdle, 1, now
	e.sessions("mac", row)
	args, err := json.Marshal(map[string]string{"machine": "mac", "session_id": supAgent, "text": "Please report the release status"})
	if err != nil {
		t.Fatal(err)
	}
	result := e.s.Tool(t.Context(), ToolCall{MachineID: "server", SessionID: "side1", Name: "agent_send", Arguments: args})
	if result.IsError || len(sentToAgent(e.f)) != 1 {
		t.Fatalf("agent_send did not reach the target: %+v", result)
	}
	// The node may skip the working row for a fast answer.
	row.Status, row.Rev, row.UpdatedAt = proto.StatusDone, 2, now.Add(time.Second)
	e.sessions("mac", row)
	expectAgentSendWake(t, e.s, "side1", "", supAgent)
	e.s.toldRecipient("side1", time.Now())
	e.s.sendDigest(t.Context())
	got := sendsToConversation(e.f, "side1")
	if len(got) != 1 || !strings.Contains(got[0], "signal="+sigAgentSendReplies) || !strings.Contains(got[0], "agent_read") {
		t.Fatalf("side conversation received %q, want the reply wake", got)
	}
	if got := sendsToConversation(e.f, "conv1"); len(got) != 0 {
		t.Fatalf("the to-do's supervisor received the sender's wake: %q", got)
	}
}
func TestAgentSendReplyReadBackConsumesPendingWakeAndAllowsNewReply(t *testing.T) {
	store := &memStore{}
	s, f := newQuietServiceOn(t, store)
	s.stopSuperviseTimers()
	ctx := t.Context()
	sentAt := time.Now().Add(-time.Minute)
	row := agentSendWakeSession("agent-a", "Auditor")
	row.UpdatedAt = sentAt.Add(-time.Second)
	f.setSessions("box", row)
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusWorking})

	// First send settles while the sender is busy, holding the wake in pending + durable outbox.
	s.trackAgentSendReplyWait(ctx, "conv1", "box", row, sentAt)
	settled := row
	settled.Status, settled.Rev, settled.UpdatedAt = proto.StatusDone, 2, sentAt.Add(2*time.Second)
	f.setSessions("box", settled)
	s.noteAgentSendReplyObserved("box", settled, sentAt.Add(2*time.Second))
	expectAgentSendWake(t, s, "conv1", "", "Auditor (box/agent-a): replied")

	// Another conversation reading the same agent must not consume conv1's wake.
	if _, err := runJSON(t, s, "conv2", "agent_read", map[string]any{"machine": "box", "session_id": row.SessionID}); err != nil {
		t.Fatal(err)
	}
	expectAgentSendWake(t, s, "conv1", "", "Auditor (box/agent-a): replied")

	// The sending conversation reading the reply retracts both pending and durable wakes.
	if _, err := runJSON(t, s, "conv1", "agent_read", map[string]any{"machine": "box", "session_id": row.SessionID}); err != nil {
		t.Fatal(err)
	}
	if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
		t.Fatalf("agent_read left pending wakes: %+v", wakes)
	}
	if durable := storedSupervisePending(t, s); len(durable) != 0 {
		t.Fatalf("agent_read left durable pending wakes: %+v", durable)
	}
	f.setSessions("server", proto.Session{SessionID: "conv1", Assistant: true, Status: proto.StatusIdle})
	s.sendDigest(ctx)
	if got := sendsToConversation(f, "conv1"); len(got) != 0 {
		t.Fatalf("sender still received wake after reading reply back: %q", got)
	}
	// A subsequent new agent_send from conv1 must still wake when its new reply arrives.
	nextSentAt := time.Now()
	s.trackAgentSendReplyWait(ctx, "conv1", "box", settled, nextSentAt)
	nextDone := settled
	nextDone.Rev, nextDone.UpdatedAt = 3, nextSentAt
	f.setSessions("box", nextDone)
	s.noteAgentSendReplyObserved("box", nextDone, nextSentAt)
	expectAgentSendWake(t, s, "conv1", "", "Auditor (box/agent-a): replied")
	s.sendDigest(ctx)
	if got := sendsToConversation(f, "conv1"); len(got) != 1 || !strings.Contains(got[0], "Auditor") {
		t.Fatalf("new reply after earlier read-back did not wake sender: %q", got)
	}
}
func TestAgentSendReplyReadBeforeFleetSettlement(t *testing.T) {
	t.Run("live_closed_transcript_read_before_fleet_sync_suppresses_stale_wake", func(t *testing.T) {
		s, f := newQuietService(t)
		s.stopSuperviseTimers()
		ctx := t.Context()
		sentAt := time.Now().Add(-10 * time.Second)
		pre := agentSendWakeSession("agent-a", "Auditor")
		pre.UpdatedAt = sentAt.Add(-time.Second)
		working := pre
		working.Status = proto.StatusWorking
		f.setSessions("box", working)
		f.items = []proto.Item{
			{ID: "u1", Role: "user", Kind: proto.KindText, Text: "check release", TS: sentAt.Add(time.Second)},
			{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "release is ready", TS: sentAt.Add(2 * time.Second)},
			{ID: "td1", Role: "assistant", Kind: "turn_duration", TS: sentAt.Add(2 * time.Second)},
		}
		s.trackAgentSendReplyWait(ctx, "conv1", "box", pre, sentAt)
		if _, err := runJSON(t, s, "conv1", "agent_read", map[string]any{"machine": "box", "session_id": pre.SessionID}); err != nil {
			t.Fatal(err)
		}
		// Delayed fleet sync / sweep arrives afterwards; must not emit a wake for the already-read turn.
		done := pre
		done.Status, done.Rev, done.UpdatedAt = proto.StatusDone, 2, sentAt.Add(2*time.Second)
		f.setSessions("box", done)
		s.noteAgentSendReplyObserved("box", done, sentAt.Add(3*time.Second))
		s.reconcileAgentSendReplyWaits("box", []proto.Session{done}, sentAt.Add(3*time.Second))
		if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
			t.Fatalf("fleet settlement after live read-back emitted stale wake: %+v", wakes)
		}
		s.sendDigest(ctx)
		if got := sendsToConversation(f, "conv1"); len(got) != 0 {
			t.Fatalf("sender received stale wake after live read-back: %q", got)
		}
	})
	t.Run("mid_turn_working_peek_keeps_waiting_for_reply", func(t *testing.T) {
		s, f := newQuietService(t)
		s.stopSuperviseTimers()
		ctx := t.Context()
		sentAt := time.Now().Add(-10 * time.Second)
		pre := agentSendWakeSession("agent-a", "Auditor")
		pre.UpdatedAt = sentAt.Add(-time.Second)
		working := pre
		working.Status = proto.StatusWorking
		f.setSessions("box", working)
		f.items = []proto.Item{
			{ID: "u1", Role: "user", Kind: proto.KindText, Text: "check release", TS: sentAt.Add(time.Second)},
			{ID: "t1", Role: "assistant", Kind: proto.KindToolUse, ToolName: "bash", TS: sentAt.Add(2 * time.Second)},
		}
		s.trackAgentSendReplyWait(ctx, "conv1", "box", pre, sentAt)
		if _, err := runJSON(t, s, "conv1", "agent_read", map[string]any{"machine": "box", "session_id": pre.SessionID}); err != nil {
			t.Fatal(err)
		}
		done := pre
		done.Status, done.Rev, done.UpdatedAt = proto.StatusDone, 2, sentAt.Add(5*time.Second)
		s.noteAgentSendReplyObserved("box", done, sentAt.Add(5*time.Second))
		expectAgentSendWake(t, s, "conv1", "", "Auditor (box/agent-a): replied")
	})
	t.Run("pre_execution_old_idle_peek_keeps_waiting_for_reply", func(t *testing.T) {
		s, f := newQuietService(t)
		s.stopSuperviseTimers()
		ctx := t.Context()
		sentAt := time.Now().Add(-10 * time.Second)
		pre := agentSendWakeSession("agent-a", "Auditor")
		pre.UpdatedAt = sentAt.Add(-5 * time.Second)
		f.setSessions("box", pre)
		f.items = []proto.Item{
			{ID: "old-a", Role: "assistant", Kind: proto.KindText, Text: "old answer", TS: sentAt.Add(-5 * time.Second)},
			{ID: "old-td", Role: "assistant", Kind: "turn_duration", TS: sentAt.Add(-5 * time.Second)},
		}
		s.trackAgentSendReplyWait(ctx, "conv1", "box", pre, sentAt)
		if _, err := runJSON(t, s, "conv1", "agent_read", map[string]any{"machine": "box", "session_id": pre.SessionID}); err != nil {
			t.Fatal(err)
		}
		done := pre
		done.Status, done.Rev, done.UpdatedAt = proto.StatusDone, 2, sentAt.Add(5*time.Second)
		s.reconcileAgentSendReplyWaits("box", []proto.Session{done}, sentAt.Add(5*time.Second))
		expectAgentSendWake(t, s, "conv1", "", "Auditor (box/agent-a): replied")
	})
	t.Run("four_task_agents_read_back_emit_zero_wakes", func(t *testing.T) {
		s, f := newQuietService(t)
		s.stopSuperviseTimers()
		ctx := t.Context()
		sentAt := time.Now().Add(-time.Minute)
		var rows []proto.Session
		for i := range 4 {
			todo, err := s.createTodo(ctx, fmt.Sprintf("Task %d", i+1), "", "conv1", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.superviseTodo(ctx, todo.ID, "conv1", nil, 0); err != nil {
				t.Fatal(err)
			}
			row := agentSendWakeSession(fmt.Sprintf("agent-%d", i+1), fmt.Sprintf("Worker %d", i+1))
			row.UpdatedAt = sentAt.Add(-time.Second)
			if err := s.linkTodoAgent(ctx, todo.ID, "box", row.SessionID, row.Title, row.Cwd, "codex"); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
			s.trackAgentSendReplyWait(ctx, "conv1", "box", row, sentAt)
		}
		// Two settle before agent_read, two have live closed transcripts before fleet sync.
		for i := range rows {
			rows[i].Rev = 2
			rows[i].UpdatedAt = sentAt.Add(2 * time.Second)
			if i < 2 {
				rows[i].Status = proto.StatusDone
			} else {
				rows[i].Status = proto.StatusWorking
			}
		}
		f.setSessions("box", rows...)
		f.items = []proto.Item{
			{ID: "a", Role: "assistant", Kind: proto.KindText, Text: "done", TS: sentAt.Add(2 * time.Second)},
			{ID: "td", Role: "assistant", Kind: "turn_duration", TS: sentAt.Add(2 * time.Second)},
		}
		s.noteAgentSendReplyObserved("box", rows[0], sentAt.Add(2*time.Second))
		s.noteAgentSendReplyObserved("box", rows[1], sentAt.Add(2*time.Second))

		for _, row := range rows {
			if _, err := runJSON(t, s, "conv1", "agent_read", map[string]any{"machine": "box", "session_id": row.SessionID}); err != nil {
				t.Fatal(err)
			}
		}
		for i := 2; i < 4; i++ {
			rows[i].Status = proto.StatusDone
			s.noteAgentSendReplyObserved("box", rows[i], sentAt.Add(3*time.Second))
		}
		if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
			t.Fatalf("all 4 read-back tasks still left pending wakes: %+v", wakes)
		}
		s.sendDigest(ctx)
		if got := sendsToConversation(f, "conv1"); len(got) != 0 {
			t.Fatalf("all 4 read-back tasks still woke main conversation: %q", got)
		}
	})
}
func TestAgentSendReplyPartialReadNarrowsBatchAndPreventsCarryover(t *testing.T) {
	s, f := newQuietService(t)
	s.stopSuperviseTimers()
	ctx := t.Context()
	sentAt := time.Now().Add(-time.Minute)
	first := agentSendWakeSession("agent-a", "Auditor")
	second := agentSendWakeSession("agent-b", "Builder")
	third := agentSendWakeSession("agent-c", "Checker")
	f.setSessions("box", first, second, third)

	// Both settle; reading A narrows the pending wake to B only; reading B retracts it.
	s.trackAgentSendReplyWait(ctx, "conv1", "box", first, sentAt)
	s.trackAgentSendReplyWait(ctx, "conv1", "box", second, sentAt)
	s.noteAgentSendReplyObserved("box", first, sentAt.Add(time.Second))
	s.noteAgentSendReplyObserved("box", second, sentAt.Add(time.Second))
	expectAgentSendWake(t, s, "conv1", "", "Auditor", "Builder")

	if _, err := runJSON(t, s, "conv1", "agent_read", map[string]any{"machine": "box", "session_id": first.SessionID}); err != nil {
		t.Fatal(err)
	}
	narrowed := expectAgentSendWake(t, s, "conv1", "", "Builder")
	if strings.Contains(narrowed.Detail, "Auditor") {
		t.Fatalf("partial read left already-read target in wake: %+v", narrowed)
	}
	// Reading B while C is added later must not carry A or B forward.
	if _, err := runJSON(t, s, "conv1", "agent_read", map[string]any{"machine": "box", "session_id": second.SessionID}); err != nil {
		t.Fatal(err)
	}
	if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
		t.Fatalf("reading the last unread target left wakes pending: %+v", wakes)
	}
	s.trackAgentSendReplyWait(ctx, "conv1", "box", third, sentAt.Add(2*time.Second))
	s.noteAgentSendReplyObserved("box", third, sentAt.Add(3*time.Second))
	onlyC := expectAgentSendWake(t, s, "conv1", "", "Checker")
	if strings.Contains(onlyC.Detail, "Auditor") || strings.Contains(onlyC.Detail, "Builder") {
		t.Fatalf("already-read targets carried into newer batch: %+v", onlyC)
	}
}
func TestAgentSendReplyHandlingActionsRetireWaits(t *testing.T) {
	t.Run("task_review_rework_clears_stale_wake_and_allows_new_send", func(t *testing.T) {
		s, f := newQuietService(t)
		s.stopSuperviseTimers()
		ctx := t.Context()
		sentAt := time.Now().Add(-time.Minute)
		todo, err := s.createTodo(ctx, "Fix login", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, todo.ID, "conv1", nil, 0); err != nil {
			t.Fatal(err)
		}
		row := agentSendWakeSession("agent-a", "Auditor")
		row.MachineID = "box"
		f.setSessions("box", row)
		if err := s.linkTodoAgent(ctx, todo.ID, "box", row.SessionID, row.Title, row.Cwd, "codex"); err != nil {
			t.Fatal(err)
		}
		s.trackAgentSendReplyWait(ctx, "conv1", "box", row, sentAt)
		s.noteAgentSendReplyObserved("box", row, sentAt.Add(time.Second))
		expectAgentSendWake(t, s, "conv1", todo.ID, "Auditor")
		if _, err := runJSON(t, s, "conv1", "task_review", map[string]any{
			"todo_id": todo.ID, "verdict": "rework", "note": "add unit test coverage",
		}); err != nil {
			t.Fatal(err)
		}
		if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
			t.Fatalf("task_review(rework) left agent_send_replies pending: %+v", wakes)
		}
		s.sendDigest(ctx)
		if got := sendsToConversation(f, "conv1"); len(got) != 0 {
			t.Fatalf("stale wake delivered after task_review(rework): %q", got)
		}
		// A fresh follow-up send after rework must still wake when its reply arrives.
		nextSentAt := time.Now()
		s.trackAgentSendReplyWait(ctx, "conv1", "box", row, nextSentAt)
		s.noteAgentSendReplyObserved("box", row, nextSentAt.Add(time.Second))
		expectAgentSendWake(t, s, "conv1", todo.ID, "Auditor")
	})
	t.Run("non_tracked_followup_agent_send_clears_prior_wait", func(t *testing.T) {
		for _, mode := range []string{"exit", "inline_completed"} {
			t.Run(mode, func(t *testing.T) {
				s, f := newQuietService(t)
				s.stopSuperviseTimers()
				ctx := t.Context()
				sentAt := time.Now().Add(-time.Minute)
				row := agentSendWakeSession("agent-a", "Auditor")
				f.setSessions("box", row)
				s.trackAgentSendReplyWait(ctx, "conv1", "box", row, sentAt)
				s.noteAgentSendReplyObserved("box", row, sentAt.Add(time.Second))
				expectAgentSendWake(t, s, "conv1", "", "Auditor")

				if mode == "exit" {
					if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
						"machine": "box", "session_id": row.SessionID, "text": "/exit",
					}); err != nil {
						t.Fatal(err)
					}
				} else {
					f.answerNode(DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
						var p struct {
							InputID string `json:"client_msg_id"`
						}
						_ = json.Unmarshal(raw, &p)
						at := time.Now()
						f.items = inlineItems(p.InputID, at)
						f.sessions["box"][0].UpdatedAt = at.Add(time.Second)
						return map[string]bool{"ok": true}, nil
					})
					if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
						"machine": "box", "session_id": row.SessionID, "text": "quick check", "wait_seconds": 1,
					}); err != nil {
						t.Fatal(err)
					}
				}
				if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
					t.Fatalf("%s did not clear prior agent_send_replies wake: %+v", mode, wakes)
				}
			})
		}
		t.Run("handoff", func(t *testing.T) {
			s, f, origin, _, receiving := handoffTestTodos(t, nil)
			s.stopSuperviseTimers()
			ctx := t.Context()
			sentAt := time.Now().Add(-time.Minute)
			row := agentSendWakeSession("receiver", "Receiver")
			s.trackAgentSendReplyWait(ctx, "conv1", "box", row, sentAt)
			s.noteAgentSendReplyObserved("box", row, sentAt.Add(time.Second))
			expectAgentSendWake(t, s, "conv1", receiving.ID, "Receiver")

			if _, err := sendHandoffTest(t, s, f, "conv1", origin.ID, receiving.ID, strings.Repeat("a", 40)); err != nil {
				t.Fatal(err)
			}
			if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
				t.Fatalf("handoff did not clear prior agent_send_replies wake: %+v", wakes)
			}
		})
	})
	t.Run("agent_interrupt_retires_wait", func(t *testing.T) {
		s, f := newQuietService(t)
		s.stopSuperviseTimers()
		ctx := t.Context()
		sentAt := time.Now().Add(-time.Minute)
		working := agentSendWakeSession("agent-a", "Auditor")
		working.MachineID, working.Status = "box", proto.StatusWorking
		f.setSessions("box", working)
		f.answerNode("session.interrupt", func(string, json.RawMessage) (any, error) {
			return map[string]bool{"settled": true}, nil
		})
		s.trackAgentSendReplyWait(ctx, "conv1", "box", working, sentAt)
		if _, err := runJSON(t, s, "conv1", "agent_interrupt", map[string]any{
			"machine": "box", "session_id": working.SessionID,
		}); err != nil {
			t.Fatal(err)
		}
		working.Status = proto.StatusInterrupted
		s.reconcileAgentSendReplyWaits("box", []proto.Session{working}, sentAt.Add(time.Second))
		if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
			t.Fatalf("interrupted target still produced wakes: %+v", wakes)
		}
	})
	t.Run("agent_archive_retires_wait_before_offline_grace", func(t *testing.T) {
		ft, row := closeTestService(t, nil)
		ft.s.stopSuperviseTimers()
		ctx := t.Context()
		sentAt := time.Now().Add(-time.Minute)
		ft.s.trackAgentSendReplyWait(ctx, "conv1", "mac", row, sentAt)
		if _, err := archiveTool(t, ft, "agent_archive", map[string]any{
			"machine": "mac", "session_id": row.SessionID,
		}); err != nil {
			t.Fatal(err)
		}
		ft.s.reconcileAgentSendReplyWaits("mac", nil, sentAt.Add(agentSendOfflineGrace+time.Second))
		if wakes := pendingAgentSendWakes(ft.s); len(wakes) != 0 {
			t.Fatalf("archived target still produced offline wake: %+v", wakes)
		}
	})
	t.Run("todo_delete_retires_wait_and_pending_wake", func(t *testing.T) {
		s, f := newQuietService(t)
		s.stopSuperviseTimers()
		ctx := t.Context()
		sentAt := time.Now().Add(-time.Minute)
		todo, err := s.createTodo(ctx, "Temporary check", "", "conv1", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.superviseTodo(ctx, todo.ID, "conv1", nil, 0); err != nil {
			t.Fatal(err)
		}
		row := agentSendWakeSession("agent-a", "Auditor")
		f.setSessions("box", row)
		if err := s.linkTodoAgent(ctx, todo.ID, "box", row.SessionID, row.Title, row.Cwd, "codex"); err != nil {
			t.Fatal(err)
		}
		s.trackAgentSendReplyWait(ctx, "conv1", "box", row, sentAt)
		s.noteAgentSendReplyObserved("box", row, sentAt.Add(time.Second))
		expectAgentSendWake(t, s, "conv1", todo.ID, "Auditor")
		if err := s.removeTodo(ctx, todo.ID); err != nil {
			t.Fatal(err)
		}
		if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
			t.Fatalf("removeTodo left pending agent_send_replies wake: %+v", wakes)
		}
	})
	t.Run("interaction_answer_retracts_needs_you_and_waits_for_post_answer_reply", func(t *testing.T) {
		s, f := newQuietService(t)
		s.stopSuperviseTimers()
		ctx := t.Context()
		sentAt := time.Now().Add(-time.Minute)
		row := agentSendWakeSession("agent-a", "Auditor")
		row.Status, row.PendingInteractions, row.Rev = proto.StatusBlocked, 1, 2
		f.setSessions("box", row)
		ix := proto.Interaction{
			ID: "ix_q1", MachineID: "box", SessionID: row.SessionID, Kind: proto.IxQuestion,
			Questions: []proto.Question{{Question: "Proceed?", Options: []proto.QuestionOption{{Label: "Yes"}, {Label: "No"}}}},
			CreatedAt: sentAt, ExpiresAt: time.Now().Add(time.Hour),
		}
		f.withQueue(ix)

		s.trackAgentSendReplyWait(ctx, "conv1", "box", row, sentAt)
		s.reconcileAgentSendReplyWaits("box", []proto.Session{row}, sentAt.Add(time.Second))
		expectAgentSendWake(t, s, "conv1", "", "Auditor (box/agent-a): needs_you")
		if _, err := runJSON(t, s, "conv1", "interaction_answer", map[string]any{
			"machine": "box", "session_id": row.SessionID, "interaction_id": ix.ID,
			"answers": map[string]string{"Proceed?": "Yes"},
		}); err != nil {
			t.Fatal(err)
		}
		if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
			t.Fatalf("interaction_answer left stale needs_you wake pending: %+v", wakes)
		}
		// After the answer unblocks the agent and it finishes replying, conv1 must be woken with replied.
		done := row
		done.Status, done.PendingInteractions, done.Rev, done.UpdatedAt = proto.StatusDone, 0, 3, time.Now().Add(time.Second)
		s.noteAgentSendReplyObserved("box", done, done.UpdatedAt)
		g := expectAgentSendWake(t, s, "conv1", "", "Auditor (box/agent-a): replied")
		if g.AgentSendIncomplete {
			t.Fatalf("post-answer replied wake should not be marked incomplete: %+v", g)
		}
	})
}
func TestAgentSendReplyPersistenceRetractionDedupAndTriedQueueRecheck(t *testing.T) {
	t.Run("restored_pending_wake_narrowed_and_retracted_by_agent_read", func(t *testing.T) {
		store := &memStore{}
		s, f := newQuietServiceOn(t, store)
		s.stopSuperviseTimers()
		ctx := t.Context()
		sentAt := time.Now().Add(-time.Minute)
		first := agentSendWakeSession("agent-a", "Auditor")
		second := agentSendWakeSession("agent-b", "Builder")
		f.setSessions("box", first, second)

		s.trackAgentSendReplyWait(ctx, "conv1", "box", first, sentAt)
		s.trackAgentSendReplyWait(ctx, "conv1", "box", second, sentAt)
		s.noteAgentSendReplyObserved("box", first, sentAt.Add(time.Second))
		s.noteAgentSendReplyObserved("box", second, sentAt.Add(time.Second))
		orig := expectAgentSendWake(t, s, "conv1", "", "Auditor", "Builder")
		// Simulate hub restart: in-memory agentSendWaits and supervise pending are lost, durable pending reloads.
		simulateSupervisionRestart(t, s)
		s.tasks.agentSendWaits.mu.Lock()
		s.tasks.agentSendWaits.batches = nil
		s.tasks.agentSendWaits.mu.Unlock()
		s.restoreSupervisePending(ctx)
		expectAgentSendWake(t, s, "conv1", "", "Auditor", "Builder")
		// Reading A narrows the restored wake to B only.
		if _, err := runJSON(t, s, "conv1", "agent_read", map[string]any{"machine": "box", "session_id": first.SessionID}); err != nil {
			t.Fatal(err)
		}
		narrowed := expectAgentSendWake(t, s, "conv1", "", "Builder")
		if strings.Contains(narrowed.Detail, "Auditor") {
			t.Fatalf("restored wake still contains already-read target: %+v", narrowed)
		}
		// Reading B retracts the restored wake completely, and restoreDigest cannot resurrect it.
		if _, err := runJSON(t, s, "conv1", "agent_read", map[string]any{"machine": "box", "session_id": second.SessionID}); err != nil {
			t.Fatal(err)
		}
		if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
			t.Fatalf("restored wake stayed pending after all targets were read: %+v", wakes)
		}
		if durable := storedSupervisePending(t, s); len(durable) != 0 {
			t.Fatalf("restored wake stayed in durable pending after all targets were read: %+v", durable)
		}
		orig.agentSendTracked = false
		s.restoreDigest([]superviseSignal{orig}, time.Time{}, time.Time{})
		if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
			t.Fatalf("restoreDigest resurrected retracted restored wake: %+v", wakes)
		}
	})
	t.Run("pre_restore_empty_key_retraction_clears_durable_pending", func(t *testing.T) {
		store := &memStore{}
		s, f := newQuietServiceOn(t, store)
		s.stopSuperviseTimers()
		ctx := t.Context()
		sentAt := time.Now().Add(-time.Minute)
		row := agentSendWakeSession("agent-a", "Auditor")
		row.MachineID = "box"
		f.setSessions("box", row)

		s.trackAgentSendReplyWait(ctx, "conv1", "box", row, sentAt)
		s.noteAgentSendReplyObserved("box", row, sentAt.Add(time.Second))
		expectAgentSendWake(t, s, "conv1", "", "Auditor")
		// Restart WITHOUT calling restoreSupervisePending yet; b.pending is empty while durable pending holds the old wake.
		simulateSupervisionRestart(t, s)
		s.tasks.agentSendWaits.mu.Lock()
		s.tasks.agentSendWaits.batches = nil
		s.tasks.agentSendWaits.mu.Unlock()
		// A new send registers a fresh wait and retracts any stale durable pending wake before restore runs.
		s.trackAgentSendReplyWait(ctx, "conv1", "box", row, time.Now())
		if durable := storedSupervisePending(t, s); len(durable) != 0 {
			t.Fatalf("pre-restore retraction left stale durable pending wake: %+v", durable)
		}
		s.restoreSupervisePending(ctx)
		if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
			t.Fatalf("restoreSupervisePending reloaded retracted durable wake: %+v", wakes)
		}
	})
	t.Run("delivery_in_flight_expansion_does_not_carry_delivered_target", func(t *testing.T) {
		s, f := newQuietService(t)
		s.stopSuperviseTimers()
		ctx := t.Context()
		sentAt := time.Now().Add(-time.Minute)
		first := agentSendWakeSession("agent-a", "Auditor")
		second := agentSendWakeSession("agent-b", "Builder")
		f.setSessions("box", first, second)

		s.trackAgentSendReplyWait(ctx, "conv1", "box", first, sentAt)
		s.noteAgentSendReplyObserved("box", first, sentAt.Add(time.Second))
		expectAgentSendWake(t, s, "conv1", "", "Auditor")
		// While deliverDigest is sending the wake for A (before defer acks/retires), conv1 sends to B.
		expanded := false
		f.onAssistantSend = func(_ *fakeHub, p map[string]any) {
			if p["session_id"] == "conv1" && !expanded {
				expanded = true
				s.trackAgentSendReplyWait(ctx, "conv1", "box", second, sentAt.Add(2*time.Second))
			}
		}
		s.sendDigest(ctx)
		if !expanded {
			t.Fatal("test hook did not fire during direct delivery")
		}
		s.noteAgentSendReplyObserved("box", second, sentAt.Add(3*time.Second))
		onlyB := expectAgentSendWake(t, s, "conv1", "", "Builder")
		if strings.Contains(onlyB.Detail, "Auditor") {
			t.Fatalf("already-delivered target carried into expanded batch: %+v", onlyB)
		}
	})
	t.Run("unconfirmed_tried_queued_wake_dropped_after_agent_read", func(t *testing.T) {
		oldLimit, oldDelays := supervisionConfirmRetryLimit, supervisionConfirmDelays
		supervisionConfirmRetryLimit, supervisionConfirmDelays = 3, nil
		t.Cleanup(func() {
			supervisionConfirmRetryLimit = oldLimit
			supervisionConfirmDelays = oldDelays
		})
		store := &memStore{}
		s, f := newQuietServiceOn(t, store)
		s.stopSuperviseTimers()
		t.Cleanup(func() { stopRelayTimer(s, "conv1") })
		ctx := t.Context()
		sentAt := time.Now().Add(-time.Minute)
		row := agentSendWakeSession("agent-a", "Auditor")
		row.MachineID = "box"
		f.setSessions("box", row)

		s.trackAgentSendReplyWait(ctx, "conv1", "box", row, sentAt)
		s.noteAgentSendReplyObserved("box", row, sentAt.Add(time.Second))
		expectAgentSendWake(t, s, "conv1", "", "Auditor")
		// Initial direct send succeeds at RPC level but never appears in transcript, queueing a tried relay.
		f.mu.Lock()
		f.omitSentItems = true
		f.mu.Unlock()
		s.sendDigest(ctx)
		stopRelayTimer(s, "conv1")
		if q := s.queuedFor("conv1"); q != 1 {
			t.Fatalf("expected 1 unconfirmed queued wake, got %d", q)
		}
		beforeRetries := len(sendsToConversation(f, "conv1"))
		// Sender reads the reply back; subsequent drain recheck must drop the tried relay instead of retrying 3 more times.
		if _, err := runJSON(t, s, "conv1", "agent_read", map[string]any{"machine": "box", "session_id": row.SessionID}); err != nil {
			t.Fatal(err)
		}
		conv1 := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
		advanceRelayLook(t, s, "conv1", 1)
		drainRelayTest(t, s, conv1)
		stopRelayTimer(s, "conv1")
		advanceRelayLook(t, s, "conv1", 2)
		drainRelayTest(t, s, conv1)
		stopRelayTimer(s, "conv1")
		if q := s.queuedFor("conv1"); q != 0 {
			t.Fatalf("tried queued wake was not dropped after agent_read: queued=%d", q)
		}
		if after := len(sendsToConversation(f, "conv1")); after != beforeRetries {
			t.Fatalf("tried queued wake retried %d extra time(s) after agent_read", after-beforeRetries)
		}
	})
	t.Run("standalone_delivery_acks_dedup_key_preventing_replay", func(t *testing.T) {
		store := &memStore{}
		s, f := newQuietServiceOn(t, store)
		s.stopSuperviseTimers()
		ctx := t.Context()
		sentAt := time.Now().Add(-time.Minute)
		row := agentSendWakeSession("agent-a", "Auditor")
		row.MachineID = "box"
		f.setSessions("box", row)

		s.trackAgentSendReplyWait(ctx, "conv1", "box", row, sentAt)
		s.noteAgentSendReplyObserved("box", row, sentAt.Add(time.Second))
		g := expectAgentSendWake(t, s, "conv1", "", "Auditor")

		s.sendDigest(ctx)
		if got := sendsToConversation(f, "conv1"); len(got) != 1 {
			t.Fatalf("initial delivery count = %d, want 1", len(got))
		}
		// Even if durable SupervisePending still held the exact same wake (e.g. crash before outbox ACK),
		// its confirmed dedup entry must block a second delivery.
		g.agentSendTracked = false
		s.updateSupervisePending(func(pending map[string]superviseSignal) {
			pending[g.id()] = g
		})
		s.supervise.mu.Lock()
		delete(s.supervise.sent, g.id())
		s.supervise.pending[g.id()] = g
		s.supervise.mu.Unlock()
		s.sendDigest(ctx)
		if got := sendsToConversation(f, "conv1"); len(got) != 1 {
			t.Fatalf("confirmed standalone wake replayed: deliveries = %d", len(got))
		}
	})
}
func TestAgentSendReplyPolicyRecoveryAndLogs(t *testing.T) {
	store := &memStore{}
	s, _ := newQuietServiceOn(t, store)
	s.stopSuperviseTimers()
	logs := &logBuffer{}
	s.logf = logs.logf
	policy := agentwait.NewReplyWakePolicy(agentwait.ReplyWakeDeferred, 10*time.Minute)
	first, second, third := agentSendWakeSession("agent-a", "Auditor"), agentSendWakeSession("agent-b", "Builder"), agentSendWakeSession("agent-c", "Checker")
	sentAt := time.Now().Add(-time.Minute)
	for _, row := range []proto.Session{first, second} {
		s.trackAgentSendReplyWaitWithPolicy(t.Context(), "conv1", "box", row, sentAt, policy)
		s.noteAgentSendReplyObserved("box", row, sentAt.Add(time.Second))
	}
	before := expectAgentSendWake(t, s, "conv1", "", "Auditor", "Builder")
	simulateSupervisionRestart(t, s)
	w := &s.tasks.agentSendWaits
	w.mu.Lock()
	w.batches = nil
	w.mu.Unlock()
	s.restoreSupervisePending(t.Context())
	s.trackAgentSendReplyWaitWithPolicy(t.Context(), "conv1", "box", third, sentAt.Add(2*time.Minute), policy)
	s.noteAgentSendReplyObserved("box", third, sentAt.Add(3*time.Minute))
	got := expectAgentSendWake(t, s, "conv1", "", "Auditor", "Builder", "Checker")
	if !got.NotBefore.Equal(before.NotBefore) {
		t.Fatalf("restart moved the deadline: before=%s after=%s", before.NotBefore, got.NotBefore)
	}
	if !strings.Contains(logs.String(), "held: deferred policy") {
		t.Fatalf("held decision is not observable: %q", logs.String())
	}
	for _, tc := range []struct {
		mode agentwait.ReplyWakeMode
		want string
	}{
		{agentwait.ReplyWakeImmediate, "delivered: immediate policy"},
		{agentwait.ReplyWakeNone, "suppressed: none policy"},
	} {
		t.Run(tc.mode.String(), func(t *testing.T) {
			s, _ := newQuietService(t)
			s.stopSuperviseTimers()
			logs := &logBuffer{}
			s.logf = logs.logf
			row := agentSendWakeSession("agent-a", "Auditor")
			s.trackAgentSendReplyWaitWithPolicy(t.Context(), "conv1", "box", row, time.Now(), agentwait.NewReplyWakePolicy(tc.mode, 10*time.Minute))
			s.noteAgentSendReplyObserved("box", row, time.Now().Add(time.Second))
			if !strings.Contains(logs.String(), tc.want) {
				t.Fatalf("runtime log does not contain %q: %q", tc.want, logs.String())
			}
		})
	}
}
