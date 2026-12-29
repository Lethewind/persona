//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery/deliverytest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func idleDigestSends(f *fakeHub, conversation string) []string {
	var out []string
	for _, send := range assistantSendsTo(f, conversation) {
		text, _ := send["text"].(string)
		if strings.Contains(text, "signal="+sigIdle) {
			out = append(out, text)
		}
	}
	return out
}
func idleWakeSends(f *fakeHub, machine, session, detail string) []string {
	var out []string
	for _, text := range sendsTo(f, machine, session) {
		if strings.Contains(text, detail) {
			out = append(out, text)
		}
	}
	return out
}
func queuedIdleWakeFixture(t *testing.T) (*Service, *fakeHub, Todo, superviseSignal, proto.Session) {
	t.Helper()
	return queuedIdleWakeFixtureOn(t, nil)
}
func queuedIdleWakeFixtureOn(t *testing.T, st Store) (*Service, *fakeHub, Todo, superviseSignal, proto.Session) {
	t.Helper()
	ctx := context.Background()
	s, f, todo := newSupervisedServiceOn(t, st)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	sid := todo.Agents[0].SessionID
	now := time.Now()
	agent := proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
		State: proto.StateUnread, LastText: "synthetic turn complete", TurnError: "synthetic turn failure", UpdatedAt: now.Add(-time.Minute),
		Loop: &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}}
	f.setSessions("box", agent)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	idle := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "turn-wake", Machine: "box", Session: sid,
		Detail: "synthetic idle after a failed turn", At: now.Add(-time.Minute)}
	turns := &s.tasks.turns
	turns.mu.Lock()
	if !s.turnsLocked(ctx) {
		turns.mu.Unlock()
		t.Fatal("cannot load the turn ledger")
	}
	turns.doc.Turns[todo.ID] = taskTurn{Machine: "box", Session: sid, Key: idle.Key, State: turnDone, Seen: now,
		Signal: &turnSignal{Kind: idle.Kind, Key: idle.Key, Machine: idle.Machine, Detail: idle.Detail}}
	turns.mu.Unlock()

	s.supervise.dedupMu.Lock()
	s.updateSupervisePending(func(pending map[string]superviseSignal) { pending[idle.id()] = idle })
	accepted := s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{idle}, s.webBase(ctx), now, time.Time{})
	s.supervise.dedupMu.Unlock()
	failSupervisionIf(t, !accepted || s.queuedFor("conv1") != 1, "real digest admission did not queue the idle: accepted=%v queue=%d", accepted, s.queuedFor("conv1"))
	turns.mu.Lock()
	told := turns.doc.Turns[todo.ID].Signal.Told != nil
	turns.mu.Unlock()
	failSupervisionIf(t, !told, "queue admission did not reserve the turn ledger")
	return s, f, todo, idle, agent
}
func TestQueuedWakeDrainReleasesDeliveryReservations(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
			s, f, todo, idle, agent := queuedIdleWakeFixtureOn(t, st)
			drainQueuedDigest(t, s, f)
			failSupervisionIf(t, s.queuedFor("conv1") != 0 || len(idleDigestSends(f, "conv1")) != 0, "future-wakeup idle was sent at the drain or not removed from the durable source queue: queue=%d sends=%q", s.queuedFor("conv1"), idleDigestSends(f, "conv1"))

			if restart {
				simulateSupervisionRestart(t, s)
			}

			s.superviseTimes = superviseTimings{}
			agent.Loop.NextAt = time.Now().Add(-time.Minute)
			f.setSessions("box", agent)
			f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
			wakeRound(s)
			if got := idleDigestSends(f, "conv1"); len(got) != 1 || !strings.Contains(got[0], idle.Detail) {
				turns := &s.tasks.turns
				turns.mu.Lock()
				sig := turns.doc.Turns[todo.ID].Signal
				turns.mu.Unlock()
				s.supervise.mu.Lock()
				pending := len(s.supervise.pending)
				s.supervise.mu.Unlock()
				t.Fatalf("expired wakeup without a new turn lost the idle: sends=%q pending=%d ledger=%+v", got, pending, sig)
			}
		})
	}
}
func TestQueuedWakeDrainKeepOrTriedDoesNotRestore(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tried bool
	}{
		{name: "queue head changed"},
		{name: "uncertain earlier delivery", tried: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _, idle, _ := queuedIdleWakeFixture(t)
			s.relays.mu.Lock()
			queued := s.relays.st.Queue["conv1"][0]
			if tc.tried {
				queued.TriedAt = time.Now().Add(-time.Second)
				s.relays.st.Queue["conv1"][0] = queued
			} else {
				queued.Text += " stale copy"
			}
			s.relays.mu.Unlock()

			_, _, keep := s.recheckQueuedDigest(context.Background(), "conv1", queued)
			wantKeep := !tc.tried
			failSupervisionIf(t, keep != wantKeep, "queue keep = %v, want %v (tried=%v)", keep, wantKeep, tc.tried)
			s.supervise.mu.Lock()
			_, restored := s.supervise.pending[idle.id()]
			s.supervise.mu.Unlock()
			failSupervisionIf(t, restored || s.queuedFor("conv1") != 1, "a kept queue entry was also restored to pending: restored=%v queue=%d", restored, s.queuedFor("conv1"))
		})
	}
}
func TestQueuedWakeDrainPersistsDeferredIdleBeforeRestore(t *testing.T) {
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s, _, _, idle, _ := queuedIdleWakeFixtureOn(t, st)
	queued := queuedRelays(s, "conv1")
	failSupervisionIf(t, len(queued) != 1, "queue fixture has %d messages", len(queued))
	ctx := context.Background()
	s.supervise.dedupMu.Lock()
	locked := true
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.recheckQueuedDigest(ctx, "conv1", queued[0])
	}()
	defer func() {
		if locked {
			s.supervise.dedupMu.Unlock()
		}
		<-done
	}()

	// Holding dedupMu stops restoreDrainedWakeSignals after the queue checkpoint. The deferred idle must already
	// have a durable outbox copy in that same checkpoint, before any in-memory restoration can run.
	waitFor(t, "the source queue rewrite before restoration", func() bool {
		var state relayState
		if _, err := st.Setting(ctx, relayKey, &state); err != nil {
			return false
		}
		return len(state.Queue["conv1"]) == 0
	})
	persisted := storedSupervisePending(t, s)
	restoredIdle := persisted[idle.id()]
	failSupervisionIf(t, restoredIdle.Key != idle.Key, "deferred idle is not durable between queue rewrite and restore: got=%+v all=%+v", restoredIdle, persisted)
	s.supervise.dedupMu.Unlock()
	locked = false
	waitFor(t, "the drain to finish", func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	})
}
func TestUndeliveredDecisionIdleIgnoresFutureWake(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	now := time.Now()
	sid := todo.Agents[0].SessionID
	f.setSessions("box", proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
		State: proto.StateNeedsYou, PendingInteractions: 1, LastText: "synthetic question", UpdatedAt: now.Add(-time.Minute),
		Loop: &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}})
	res, err := s.decisionNotDelivered(context.Background(), todo.ID, now.Add(-time.Minute), "use the safe option", errors.New("synthetic send failure"))
	requireSupervisionOK(t, err)
	failSupervisionIf(t, !res.taken || res.undelivered == nil, "decision failure was not handed off: %+v", res)
	waitFor(t, "the undelivered decision to reach its supervisor despite the future wakeup", func() bool {
		return len(idleDigestSends(f, "conv1")) == 1
	})
	handoffs := idleDigestSends(f, "conv1")
	failSupervisionIf(t, !strings.Contains(handoffs[0], "use the safe option"), "the handoff lost the owner's decision: %q", handoffs)
}
func TestUndeliveredDecisionIdleSurvivesOrdinaryIdle(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	now := time.Now()
	sid := todo.Agents[0].SessionID
	f.setSessions("box", proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
		State: proto.StateUnread, TurnError: "synthetic turn failure", UpdatedAt: now.Add(-time.Minute),
		Loop: &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}})
	res, err := s.decisionNotDelivered(context.Background(), todo.ID, now.Add(-time.Minute), "use the safe option", errors.New("synthetic send failure"))
	requireSupervisionOK(t, err)
	failSupervisionIf(t, !res.taken || res.undelivered == nil, "decision failure was not handed off: %+v", res)
	s.signal(superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "wake-turn-2", Machine: "box", Session: sid,
		Detail: "synthetic ordinary idle", At: now})
	s.superviseTimes = superviseTimings{gather: 1, every: 1, urgent: 1}
	wakeRound(s)
	if got := idleDigestSends(f, "conv1"); len(got) != 1 || !strings.Contains(got[0], "use the safe option") {
		s.supervise.mu.Lock()
		merged := s.supervise.pending[decisionHandbackSlot(todo.ID, "undelivered|"+now.Add(-time.Minute).UTC().Format(time.RFC3339Nano))]
		s.supervise.mu.Unlock()
		t.Fatalf("an ordinary idle replaced the undelivered decision: sends=%q merged=%+v", got, merged)
	}
}
func TestMergeSignalsPreservesUndeliveredDecision(t *testing.T) {
	handoff := superviseSignal{Todo: "todo_1", Kind: sigIdle, Key: "undelivered-1", Handoff: true, Detail: "use the safe option"}
	ordinary := superviseSignal{Todo: "todo_1", Kind: sigIdle, Key: "wake-turn-2", Detail: "synthetic ordinary idle"}
	got := mergeSignals([]superviseSignal{handoff}, []superviseSignal{ordinary})
	failSupervisionIf(t, len(got) != 1 || !got[0].Handoff || !strings.Contains(got[0].Detail, handoff.Detail), "ordinary idle replaced handoff detail: %+v", got)
}
func TestForgetSupervisionKeepsNewerSignalKey(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	old := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "old-turn", Detail: "synthetic idle"}
	e, ok := s.digestEntry(context.Background(), old, testWeb)
	failSupervisionIf(t, !ok, "the idle does not render")
	fingerprint, _ := digestFingerprint(e, old)
	s.supervise.dedup = map[string]superviseFingerprint{fingerprint: {Key: "new-turn"}}
	requireSupervisionOK(t, s.forgetSupervision(context.Background(), []superviseSignal{old}, testWeb))
	remaining := s.supervise.dedup[fingerprint]
	failSupervisionIf(t, remaining.Key != "new-turn", "releasing an old idle deleted a newer signal's fingerprint: %+v", remaining)
}
func TestUndeliveredDecisionQueuedDrainIgnoresFutureWake(t *testing.T) {
	ctx := context.Background()
	s, f, todo := newSupervisedService(t)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	now := time.Now()
	sid := todo.Agents[0].SessionID
	f.setSessions("box", proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
		State: proto.StateNeedsYou, PendingInteractions: 1, LastText: "synthetic question", UpdatedAt: now.Add(-time.Minute),
		Loop: &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}})
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	s.decisionNotDelivered(ctx, todo.ID, now.Add(-time.Minute), "use the safe option", errors.New("synthetic send failure"))
	s.supervise.mu.Lock()
	var handoff superviseSignal
	for _, g := range s.supervise.pending {
		if g.Todo == todo.ID && g.Kind == sigIdle {
			handoff = g
		}
	}
	s.supervise.mu.Unlock()
	failSupervisionIf(t, handoff.Todo == "", "the failed decision did not queue its handoff")
	s.supervise.dedupMu.Lock()
	accepted := s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{handoff}, s.webBase(ctx), now, time.Time{})
	s.supervise.dedupMu.Unlock()
	failSupervisionIf(t, !accepted || s.queuedFor("conv1") != 1, "the handoff was not admitted to the real queue: accepted=%v queue=%d", accepted, s.queuedFor("conv1"))
	drainQueuedDigest(t, s, f)
	if got := idleDigestSends(f, "conv1"); len(got) != 1 || !strings.Contains(got[0], "use the safe option") {
		t.Fatalf("queued handoff was suppressed by the future wakeup: sends=%q queue=%d", got, s.queuedFor("conv1"))
	}
}

func TestUndeliveredDecisionIdleRestartIgnoresFutureWake(t *testing.T) {
	ctx := context.Background()
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s, f, todo := newSupervisedServiceOn(t, st)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	// The handoff skips the gather (#17099), so the hour above does not keep it until the simulated restart: hold the
	// digest timer, as if the manager stopped before its digest ran. The explicit wakeRound below still delivers.
	s.stopSuperviseTimers()
	now := time.Now()
	sid := todo.Agents[0].SessionID
	f.setSessions("box", proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
		State: proto.StateNeedsYou, PendingInteractions: 1, LastText: "synthetic question", UpdatedAt: now.Add(-time.Minute),
		Loop: &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}})
	turns := &s.tasks.turns
	turns.mu.Lock()
	if !s.turnsLocked(ctx) {
		turns.mu.Unlock()
		t.Fatal("cannot load the turn ledger")
	}
	turns.doc.Turns[todo.ID] = taskTurn{Machine: "box", Session: sid, Key: "decision-turn", State: turnDone, Seen: now}
	turns.mu.Unlock()
	askedAt := now.Add(-time.Minute)
	s.decisionNotDelivered(ctx, todo.ID, askedAt, "use the safe option", errors.New("synthetic send failure"))
	id := decisionHandbackSlot(todo.ID, "undelivered|"+askedAt.UTC().Format(time.RFC3339Nano))
	s.supervise.mu.Lock()
	handoff := s.supervise.pending[id]
	s.supervise.mu.Unlock()
	failSupervisionIf(t, handoff.Key == "" || storedSupervisePending(t, s)[id].Key != handoff.Key, "the handoff was not durable before restart: memory=%+v stored=%+v", handoff, storedSupervisePending(t, s))
	simulateSupervisionRestart(t, s)
	s.restoreSupervisePending(ctx)
	s.supervise.mu.Lock()
	restored := s.supervise.pending[id]
	s.supervise.mu.Unlock()
	failSupervisionIf(t, restored.Key != handoff.Key || !restored.Handoff, "the real outbox reload lost the handoff: restored=%+v stored=%+v", restored, storedSupervisePending(t, s))
	s.superviseTimes = superviseTimings{gather: 1, every: 1, urgent: 1}
	wakeRound(s)
	if got := idleDigestSends(f, "conv1"); len(got) != 1 || !strings.Contains(got[0], "use the safe option") {
		s.supervise.mu.Lock()
		pending := s.supervise.pending[id]
		last := s.supervise.last
		s.supervise.mu.Unlock()
		t.Fatalf("restarted handoff was not delivered: sends=%q restored=%+v pending=%+v last=%v stored=%+v", got, restored, pending, last, storedSupervisePending(t, s))
	}
}

func TestAutomaticReviewUnsentReworkIdleIgnoresFutureWake(t *testing.T) {
	s, f, todo, n := supervisedReview(t)
	a := autoReviewOf(s, todo.ID)
	now := time.Now()
	sid := todo.Agents[0].SessionID
	f.setSessions("box",
		proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
			State: proto.StateNeedsYou, PendingInteractions: 1, LastText: "synthetic review question", UpdatedAt: now.Add(-time.Minute),
			Loop: &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}},
		proto.Session{SessionID: a.SessionID, MachineID: "box", Cwd: reviewCopy, Agent: "claude", Status: proto.StatusDone, UpdatedAt: now})
	f.mu.Lock()
	f.failSend = errors.New("synthetic rework delivery failure")
	f.mu.Unlock()
	n.answer(f, a.SessionID, "1. P0 login/view.swift:11 fix the blocking regression\n<review-findings count=\"1\" blocking=\"1\"/>")
	s.autoReviewTurnEnded(context.Background(), "box", a.SessionID)
	// A worker with a pending wakeup is an active loop: since #21624 its blocking findings are not sent back as
	// automatic rework but go to the supervisor with the reason, and the future wakeup does not hold them back.
	waitFor(t, "the blocking findings to reach the supervisor despite the future wakeup", func() bool {
		for _, send := range assistantSendsTo(f, "conv1") {
			if text, _ := send["text"].(string); strings.Contains(text, "signal="+sigReview) && strings.Contains(text, "login/view.swift:11") {
				return true
			}
		}
		return false
	})
	wakeups := idleWakeSends(f, "box", sid, "login/view.swift:11")
	failSupervisionIf(t, len(wakeups) != 0, "automatic rework went to a worker with an active loop: %q", wakeups)
}

func TestFutureNativeWakeFailOpenBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*Todo, *proto.Session, *proto.Session, time.Time)
		wake  bool // the future wakeup holds the idle: retry is the wake time, and a stopped-state conflict does not win
	}{
		{name: "turn error beside a future wakeup", wake: true, setup: func(_ *Todo, c, _ *proto.Session, now time.Time) {
			c.TurnError, c.Loop = "synthetic turn failure", &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}
		}},
		{name: "needs you beside a future wakeup", wake: true, setup: func(_ *Todo, c, _ *proto.Session, now time.Time) {
			c.State, c.PendingInteractions, c.Loop = proto.StateNeedsYou, 1, &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}
		}},
		{name: "another current agent has no wakeup", setup: func(todo *Todo, c, other *proto.Session, now time.Time) {
			c.TurnError = "synthetic turn failure"
			c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}
			todo.Agents = append(todo.Agents, TodoAgent{MachineID: other.MachineID, SessionID: other.SessionID, Cwd: other.Cwd, Source: "manual"})
		}},
		{name: "offline agent", setup: func(_ *Todo, c, _ *proto.Session, now time.Time) {
			c.Status = proto.StatusOffline
			c.State = proto.StateNeedsYou
			c.PendingInteractions = 1
			c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}
		}},
		{name: "read only agent", setup: func(_ *Todo, c, _ *proto.Session, now time.Time) {
			c.State = proto.StateNeedsYou
			c.PendingInteractions = 1
			c.ReadOnlyReason = "synthetic read-only session"
			c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}
		}},
		{name: "queued input", setup: func(_ *Todo, c, _ *proto.Session, now time.Time) {
			c.Queued = []string{"synthetic queued input"}
			c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}
		}},
		{name: "queued input and turn error", setup: func(_ *Todo, c, _ *proto.Session, now time.Time) {
			c.Queued = []string{"synthetic queued input"}
			c.TurnError = "synthetic turn failure"
			c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}
		}},
		{name: "queued input and needs you", setup: func(_ *Todo, c, _ *proto.Session, now time.Time) {
			c.Queued = []string{"synthetic queued input"}
			c.State = proto.StateNeedsYou
			c.PendingInteractions = 1
			c.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo, c, now := mechanicalFixture(t)
			todo.Delivery = nil
			other := c
			other.SessionID = "mech-agent-2"
			tc.setup(&todo, &c, &other, now)
			f.setSessions("box", c, other)
			s.todos.mu.Lock()
			copy := copyTodoLocked(&todo)
			s.todos.todos[todo.ID] = &copy
			s.todos.mu.Unlock()
			g := superviseSignal{Todo: todo.ID, Kind: sigIdle, Machine: c.MachineID, Session: c.SessionID, Key: "turn-1"}
			handled, retry := s.mechanicalSignal(context.Background(), g, now)
			want := map[bool]time.Time{true: now.Add(time.Hour)}[tc.wake]
			failSupervisionIf(t, handled || !retry.Equal(want), "handled=%v retry=%v, want retry %v", handled, retry, want)
		})
	}
}

func TestLeaderAgentFinalWakeScreen(t *testing.T) {
	s, f := newQuietService(t)
	startTaskLeader(t, s, f)
	worker := planWorker(t, s, f, nil)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	now := time.Now()
	sid := worker.Agents[0].SessionID
	leader := proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusIdle, UpdatedAt: now}
	agent := proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
		State: proto.StateUnread, TurnError: "synthetic turn failure", LastText: "synthetic worker reply", UpdatedAt: now.Add(-time.Minute)}
	f.setSessions("box", leader, agent)
	first := true
	f.mu.Lock()
	f.onList = func(f *fakeHub, machine string) {
		if machine != "box" {
			return
		}
		if first {
			first = false
			return
		}
		rows := append([]proto.Session(nil), f.sessions["box"]...)
		for i := range rows {
			if rows[i].SessionID == sid {
				rows[i].Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}
			}
		}
		f.sessions["box"] = rows
	}
	f.mu.Unlock()
	idle := superviseSignal{Todo: worker.ID, Kind: sigIdle, Key: "leader-turn-wake", Machine: "box", Session: sid,
		Detail: "synthetic worker idle", At: now.Add(-time.Minute)}
	s.superviseTimes = superviseTimings{}
	wakeRound(s, idle)
	f.mu.Lock()
	f.onList = nil
	f.mu.Unlock()
	leaderWakes := idleWakeSends(f, "box", "s1", idle.Detail)
	failSupervisionIf(t, len(leaderWakes) != 0, "the leader-agent final boundary released an idle beside a future wakeup: %q", leaderWakes)
	s.supervise.mu.Lock()
	_, pending := s.supervise.pending[idle.id()]
	s.supervise.mu.Unlock()
	failSupervisionIf(t, !pending, "the deferred leader idle was not restored")

	agent.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(-time.Minute)}
	f.setSessions("box", leader, agent)
	wakeRound(s)
	if got := idleWakeSends(f, "box", "s1", idle.Detail); len(got) != 1 || !strings.Contains(got[0], idle.Detail) {
		t.Fatalf("the leader did not receive the idle after its wakeup expired: %q", got)
	}
}
func TestUndeliveredDecisionOutboxIsolatesOriginalAsksAndOtherHandoffs(t *testing.T) {
	t.Setenv("PERSONA_RELAY_ROW_WRITES", "0")
	database := todoTestDB(t)
	s, f, todo := newSupervisedServiceOn(t, database)
	s.stopSuperviseTimers()
	deliverytest.CheckOutbox(t, database, todo.ID, deliverytest.Outbox{
		Decision: func(at time.Time, choice string) bool {
			return s.handUndeliveredDecision(t.Context(), todo.ID, at, choice, errors.New("worker stopped"))
		},
		Other: func(key, detail string) bool {
			return s.signalReplacing(nil, superviseSignal{Todo: todo.ID, Kind: sigIdle, Handoff: true, Key: key, Detail: detail})
		},
		Restart: func() { simulateSupervisionRestart(t, s); s.restoreSupervisePending(t.Context()) },
		Wake:    func() { wakeRound(s) },
		Sent:    func() []string { return idleDigestSends(f, "conv1") },
	})
}

func TestUndeliveredDecisionHandoffSuppressionSettles(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*testing.T, *Service, Todo)
	}{
		{"supervision off", func(t *testing.T, s *Service, _ Todo) {
			setSettings(t, s, func(v *Settings) { v.AutoSupervisionMode = supervisionModeOff })
		}},
		{"reporting stopped", func(t *testing.T, s *Service, todo Todo) {
			s.markReporter(t.Context(), "box", todo.Origin)
			s.setReporterStopped(t.Context(), todo.Origin, "app")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := newSupervisedService(t)
			tc.set(t, s, todo)
			res, err := s.decisionNotDelivered(t.Context(), todo.ID, time.Now().Add(-time.Minute), "use the safe option", errors.New("no Agent"))
			failSupervisionIf(t, err != nil || !res.taken || res.undelivered == nil || len(idleDigestSends(f, "conv1")) != 0, "suppressed handoff: result=%+v err=%v sends=%q", res, err, idleDigestSends(f, "conv1"))
		})
	}
	st := &memStore{}
	s, _, todo := newSupervisedService(t)
	s.stopSuperviseTimers()
	s.setStore(func() Store { return st })
	st.FailPuts(errors.New("outbox down"))
	failSupervisionIf(t, s.handUndeliveredDecision(t.Context(), todo.ID, time.Now().Add(-time.Minute), "use the safe option", errors.New("no Agent")), "outbox write failure treated as handled")
}
