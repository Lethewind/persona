//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Every signal has one custody class (#22427): work handed back and decisions go at once, notices wait.
func TestSupervisionSignalCustodyClasses(t *testing.T) {
	of := func(kinds ...string) (out []superviseSignal) {
		for _, k := range kinds {
			out = append(out, superviseSignal{Kind: k})
		}
		return out
	}
	for want, signals := range map[custody.Class][]superviseSignal{
		custody.ClassReturn(): append(of(sigReview, sigIdle, sigUnjudged, sigAllStopped, sigTimedOut, sigInterrupted, sigFailed,
			sigStarted, sigOrphaned, sigRecovered, sigAgentSendReplies, sigHandoffResult, sigPRMerged, sigParentCloseout, sigCoveredByDone, sigPREvent),
			superviseSignal{Kind: sigReport, Report: upReportDone}, superviseSignal{Kind: sigIdle, Handoff: true}, superviseSignal{Kind: sigCoveredByDone, CoveredByDone: &coveredByDoneSignal{Outcome: "done"}},
			superviseSignal{Kind: sigInbox, Report: inboxForwardFailure, Inbox: &prompts.SuperviseInbox{}}),
		custody.ClassDecision(): append(of(sigNeedsYou, sigAsk, sigEscalated, sigDecide, sigDecisionReply, sigParkDecided,
			sigOwnerCannot, sigRecheck, sigUndecidable, sigParkedDue, sigStuck, sigTodoReady, sigPRConflict, sigEstimateDue,
			sigBlockersUnblocked, sigMergeTrainTurn, sigWriteConflict, sigBgJobAlert, sigBgJobEscalated, sigBgJobCompleted), superviseSignal{Kind: sigReport, Report: upReportQuestion},
			superviseSignal{Kind: sigReport, Report: upReportBlocked}, superviseSignal{Kind: sigStalled, Report: upReportBlocked},
			superviseSignal{Kind: sigCheck, Report: checkDecidedReport}),
		custody.ClassNotice(): append(of(sigStalled, sigNoProgress, sigLoopNoop, sigDraftPR, sigParkedSummary, sigInbox),
			superviseSignal{Kind: sigReport, Report: upReportProgress}, superviseSignal{Kind: sigUnjudged, JudgeDown: true},
			superviseSignal{Kind: sigCheck, Report: checkNoProgressReport}, superviseSignal{Kind: sigCoveredByDone, CoveredByDone: &coveredByDoneSignal{HealthReason: "long_park"}}),
	} {
		for _, g := range signals {
			if g.custodyClass() != want || g.immediate() == (want == custody.ClassNotice()) {
				t.Errorf("%s/%s: not its class (immediate %v)", g.Kind, g.Report, g.immediate())
			}
		}
	}
}

// #22427: the cooldown a routine notice started holds no done report or stop after it; they take the notice along.
func TestReturnedCustodyBypassesTheRoutineCooldown(t *testing.T) {
	told := time.Date(2026, 12, 3, 22, 49, 55, 0, time.UTC)
	now := told.Add(time.Minute)
	for _, returned := range []superviseSignal{
		{Todo: "todo_done", Kind: sigReport, Report: upReportDone, Key: "done-1", At: now},
		{Todo: "todo_done", Kind: sigReview, Key: "review-1", At: now},
		{Todo: "todo_done", Kind: sigIdle, Key: "idle-1", At: now},
	} {
		s := withKnowledge(&Service{})
		s.supervise.init()
		s.toldRecipient("lead", told)
		held := superviseSignal{Todo: "todo_other", Kind: sigNoProgress, Key: "np-1", At: told.Add(30 * time.Second)}
		if order := s.gateDigestBatches([]string{"lead"}, map[string][]superviseSignal{"lead": {held}}, now, 0, 10*time.Minute); len(order) != 0 {
			t.Fatalf("a notice inside the cooldown was not held: %v", order)
		}
		groups := map[string][]superviseSignal{"lead": {returned}}
		order := s.gateDigestBatches([]string{"lead"}, groups, now, 0, 10*time.Minute)
		if !slices.Equal(order, []string{"lead"}) || len(groups["lead"]) != 2 || len(s.supervise.pending) != 0 {
			t.Fatalf("%s/%s was held by the routine cooldown: order=%v groups=%v pending=%v", returned.Kind, returned.Report, order, groups["lead"], s.supervise.pending)
		}
	}
}

func TestStartedSignalBypassesRoutineCooldownAfterFailedStart(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 22, 46, 0, time.UTC)
	s := withKnowledge(&Service{})
	s.supervise.init()
	// Simulate an immediate sigFailed delivered 34s earlier, setting told[recipient].
	s.toldRecipient("main", now.Add(-34*time.Second))
	groups := map[string][]superviseSignal{
		"main": {{Todo: "todo_retry", Kind: sigStarted, Key: "started-1", At: now}},
	}
	order := s.gateDigestBatches([]string{"main"}, groups, now, 0, 10*time.Minute)
	if !slices.Equal(order, []string{"main"}) || len(groups["main"]) != 1 || len(s.supervise.pending) != 0 {
		t.Fatalf("sigStarted was held by 10m routine cooldown: order=%v groups=%v pending=%v", order, groups, s.supervise.pending)
	}
}

func TestDigestWaitWithBatchDefaultMatchesLegacy(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	p := shortSuperviseTimings
	cases := [][]superviseSignal{
		nil,
		{{Kind: sigReview, At: now}},
		{{Kind: sigNeedsYou, At: now.Add(-time.Minute)}},
		{{Kind: sigFailed, At: now}, {Kind: sigStalled, At: now.Add(-time.Second)}},
	}
	for _, last := range []time.Time{{}, now.Add(-time.Hour), now} {
		for _, pending := range cases {
			want, wantOK := digestWait(now, last, pending, p)
			got, gotOK := digestWaitWithBatch(now, last, pending, p, 0)
			if got != want || gotOK != wantOK {
				t.Errorf("last=%v pending=%v: got (%v, %v), legacy (%v, %v)", last, pending, got, gotOK, want, wantOK)
			}
		}
	}
}

func TestSupervisionBatchAnchorsFirstRoutineSignal(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	s := withKnowledge(&Service{})
	s.supervise.init()
	first := superviseSignal{Todo: "first", Kind: sigStalled, Key: "one", At: now.Add(-2 * time.Minute)}
	second := superviseSignal{Todo: "second", Kind: sigNoProgress, Key: "two", At: now.Add(-time.Minute)}
	groups := map[string][]superviseSignal{"recipient": {first, second}}
	if order := s.gateDigestBatches([]string{"recipient"}, groups, now, 45*time.Minute, 0); len(order) != 0 {
		t.Fatalf("routine batch released early: %v", order)
	}
	want := first.At.Add(45 * time.Minute)
	if got := s.supervise.batch["recipient"]; !got.Equal(want) {
		t.Fatalf("deadline = %v, want first signal anchor %v", got, want)
	}
	if len(s.supervise.pending) != 2 {
		t.Fatalf("held %d signals, want 2", len(s.supervise.pending))
	}
	for _, g := range s.supervise.pending {
		if g.batchTo != "recipient" || !g.batchUntil.Equal(want) {
			t.Errorf("held signal lost its recipient deadline: %+v", g)
		}
	}
}

func TestSupervisionBatchRecipientsHaveIndependentDeadlines(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	s := withKnowledge(&Service{})
	s.supervise.init()
	s.supervise.batch["due"] = now.Add(-time.Second)
	s.supervise.batch["later"] = now.Add(time.Hour)
	groups := map[string][]superviseSignal{
		"due":   {{Todo: "due-task", Kind: sigStalled, Key: "due", At: now.Add(-time.Hour)}},
		"later": {{Todo: "later-task", Kind: sigStalled, Key: "later", At: now.Add(-time.Hour)}},
	}
	order := s.gateDigestBatches([]string{"due", "later"}, groups, now, time.Hour, 0)
	failSupervisionIf(t, !slices.Equal(order, []string{"due"}), "released recipients = %v, want only due", order)
	if len(groups["due"]) != 1 || len(s.supervise.pending) != 1 {
		t.Fatalf("wrong release/hold: groups=%v pending=%v", groups, s.supervise.pending)
	}
	held := s.supervise.pending["later-task|"+sigStalled]
	failSupervisionIf(t, held.batchTo != "later" || !held.batchUntil.Equal(now.Add(time.Hour)), "the other recipient's deadline changed: %+v", held)
}

func TestSupervisionBatchImmediateReleasesWholeRecipientDigest(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	shortSupervise(t, s)
	setSettings(t, s, func(v *Settings) { v.SupervisionBatchMinutes = ptr(60) })
	routine := superviseSignal{Todo: todo.ID, Kind: sigStalled, Key: "routine-batch", Detail: "routine detail", Minutes: 50}
	s.queueSignal(routine)
	waitFor(t, "the routine signal to be held", func() bool {
		s.supervise.mu.Lock()
		defer s.supervise.mu.Unlock()
		return !s.supervise.pending[routine.id()].batchUntil.IsZero()
	})
	requireSupervisionEqual(t, len(assistantSendsTo(f, "conv1")), 0, "routine signal was not batched: %d sends")
	s.queueSignal(superviseSignal{Todo: todo.ID, Kind: sigFailed, Key: "immediate-failed", Detail: "start failed"})
	waitFor(t, "the mixed immediate digest", func() bool { return len(assistantSendsTo(f, "conv1")) == 1 })
	send := lastSendTo(f, "conv1")
	text, _ := send["text"].(string)
	for _, want := range []string{"signal=" + sigStalled, "signal=" + sigFailed, "routine detail", "start failed"} {
		if !strings.Contains(text, want) {
			t.Errorf("mixed digest lacks %q:\n%s", want, text)
		}
	}
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	if len(s.supervise.pending) != 0 || !s.supervise.batch["conv1"].IsZero() {
		t.Fatalf("released recipient still has batch state: pending=%v batch=%v", s.supervise.pending, s.supervise.batch)
	}
}

func TestSupervisionBatchImmediateRescreensReleasedIdleWake(t *testing.T) {
	for _, tc := range []struct {
		name     string
		next     time.Duration
		stop     bool
		needsYou bool
		wantIdle bool
	}{
		{name: "future wakeup suppresses idle"},
		{name: "future wakeup suppresses idle beside needs you", needsYou: true},
		{name: "expired wakeup still sends idle", next: -time.Minute, wantIdle: true},
		{name: "stop true still sends idle", stop: true, wantIdle: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, todo := newSupervisedService(t)
			superviseTimed(t, s, heldSuperviseTimings())
			sid := todo.Agents[0].SessionID
			now := time.Now()
			sess := proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
				State: proto.StateUnread, LastText: "synthetic turn complete", UpdatedAt: now.Add(-time.Minute)}
			f.setSessions("box", sess)
			idle := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "turn-wake", Detail: "synthetic idle", At: now.Add(-time.Minute)}
			s.queueSignal(idle)
			waitFor(t, "the idle signal to be pending", func() bool {
				s.supervise.mu.Lock()
				defer s.supervise.mu.Unlock()
				_, ok := s.supervise.pending[idle.id()]
				return ok
			})
			requireSupervisionEqual(t, len(assistantSendsTo(f, "conv1")), 0, "idle signal went out while gathering: %d sends")

			// The wake is scheduled after the idle was gathered, before the digest that carries it goes.
			sess.Loop = &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}
			if tc.next != 0 {
				sess.Loop.NextAt = now.Add(tc.next)
			}
			if tc.stop {
				meta := transcript.Meta{Loop: sess.Loop}
				transcript.ParseLine(1, []byte(`{"type":"assistant","timestamp":"2026-11-22T10:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"wake-stop","name":"ScheduleWakeup","input":{"stop":true}}]}}`), &meta)
				sess.Loop = meta.Loop
			}
			immediate := superviseSignal{Todo: todo.ID, Kind: sigReport, Report: upReportQuestion,
				Key: "question", Detail: "synthetic question", At: now}
			if tc.needsYou {
				sess.State = proto.StateNeedsYou
				sess.PendingInteractions = 1
				immediate.Kind, immediate.Report = sigNeedsYou, ""
				immediate.Key, immediate.Detail = "needs-you", "synthetic answer needed"
			}
			f.setSessions("box", sess)
			s.queueSignal(immediate)
			rearmDigest(s)
			waitFor(t, "the immediate digest", func() bool { return len(assistantSendsTo(f, "conv1")) == 1 })
			text, _ := lastSendTo(f, "conv1")["text"].(string)
			if !strings.Contains(text, "signal="+immediate.Kind) && !strings.Contains(text, "+"+immediate.Kind) { // a report joins its turn's stop (joinTurnReports)
				t.Fatalf("immediate signal was not delivered: %s", text)
			}
			if got := strings.Contains(text, "signal="+sigIdle); got != tc.wantIdle {
				t.Fatalf("idle delivered = %v, want %v: %s", got, tc.wantIdle, text)
			}
			if !tc.wantIdle {
				s.supervise.digestMu.Lock() // a digest rescreening the released idle holds it out of pending until it ends
				s.supervise.mu.Lock()
				deferred, ok := s.supervise.pending[idle.id()]
				s.supervise.mu.Unlock()
				s.supervise.digestMu.Unlock()
				failSupervisionIf(t, !ok || deferred.batchTo != "" || !deferred.batchUntil.IsZero(), "deferred idle retained its released batch: pending=%v signal=%+v", ok, deferred)
			}
		})
	}
	t.Run("queued drain rechecks future wake", func(t *testing.T) {
		s, f, todo := newSupervisedService(t)
		shortSupervise(t, s)
		sid := todo.Agents[0].SessionID
		now := time.Now()
		f.setSessions("box", proto.Session{SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusDone,
			State: proto.StateUnread, LastText: "synthetic turn complete", UpdatedAt: now.Add(-time.Minute),
			Loop: &proto.LoopInfo{Kind: "wakeup", NextAt: now.Add(time.Hour)}})
		idle := superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: "turn-wake", Detail: "synthetic idle", At: now.Add(-time.Minute)}
		msg := relayMsg{From: superviseTool, Tool: superviseTool, Text: "synthetic supervision", Signals: encodeDigestSignals([]superviseSignal{idle}), At: now}
		if n, err := s.queueRelayDurable("conv1", msg); err != nil || n != 1 {
			t.Fatalf("queue synthetic supervision: n=%d err=%v", n, err)
		}
		s.relays.mu.Lock()
		queued := s.relays.st.Queue["conv1"][0]
		s.relays.mu.Unlock()
		s.supervise.mu.Lock()
		s.supervise.init()
		s.supervise.mu.Unlock()

		_, stale, keep := s.recheckQueuedDigest(context.Background(), "conv1", queued)
		failSupervisionIf(t, keep || !stale, "future-wakeup idle remained in the drained digest: stale=%v keep=%v", stale, keep)
		s.supervise.mu.Lock()
		_, deferred := s.supervise.pending[idle.id()]
		s.supervise.mu.Unlock()
		failSupervisionIf(t, !deferred, "the queued future-wakeup idle was not restored for rescreening")
	})
}

func TestSupervisionBatchRealRecipientsDoNotHoldEachOther(t *testing.T) {
	supervisedBubble(t, func(t *testing.T, s *Service, f *fakeHub, todo Todo) { // the background recipient's own deadline passes on the bubble's clock
		s.noBackground = false // as newBackgroundService
		f.mu.Lock()
		f.made = 100
		f.mu.Unlock()
		shortSupervise(t, s)
		bg := withBackgroundBG1(t, s, f)
		setSettings(t, s, func(v *Settings) { v.SupervisionBatchMinutes = ptr(1) })
		now := time.Now()
		wakeRound(s,
			superviseSignal{Todo: todo.ID, Kind: sigStalled, Key: "main-due", To: "conv1", At: now.Add(-2 * time.Minute), Minutes: 50},
			superviseSignal{Todo: todo.ID, Kind: sigUnjudged, JudgeDown: true, Key: "background-later", Detail: "the judge is down", To: bg, At: now.Add(-58 * time.Second)},
		)
		requireSupervisionEqual(t, len(assistantSendsTo(f, "conv1")), 1, "due main recipient got %d messages, want 1")
		requireSupervisionEqual(t, len(assistantSendsTo(f, bg)), 0, "the other recipient's deadline was released early: %d messages")
		waitFor(t, "the background recipient's own deadline", func() bool { return len(assistantSendsTo(f, bg)) == 1 })
		requireSupervisionEqual(t, len(assistantSendsTo(f, "conv1")), 1, "the background batch woke the main recipient again: %d messages")
	})
}

func TestSupervisionBatchDueDigestsUseExistingBusyQueue(t *testing.T) {
	s, f, todo := newBackgroundService(t)
	shortSupervise(t, s)
	bg := withBackgroundBG1(t, s, f)
	setSettings(t, s, func(v *Settings) { v.SupervisionBatchMinutes = ptr(1) })
	listRound(f, bg, proto.StatusWorking, false)
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigStalled, Key: "batch-one", To: bg, At: time.Now().Add(-2 * time.Minute), Minutes: 50})
	wakeRound(s, superviseSignal{Todo: todo.ID, Kind: sigUnjudged, JudgeDown: true, Key: "batch-two", Detail: "the judge is down", To: bg, At: time.Now().Add(-2 * time.Minute)})
	if n := s.queuedFor(bg); n != 1 || len(assistantSendsTo(f, bg)) != 0 {
		t.Fatalf("two due batches made %d queued messages and %d sends; want one queued, no sends", n, len(assistantSendsTo(f, bg)))
	}
	s.drainRelays("server", listRound(f, bg, proto.StatusIdle, false))
	waitFor(t, "the one merged supervision round", func() bool { return len(assistantSendsTo(f, bg)) == 1 })
	settleService(t, s)
	send := lastSendTo(f, bg)
	text, _ := send["text"].(string)
	for _, want := range []string{"signal=" + sigStalled, "signal=" + sigUnjudged} {
		if !strings.Contains(text, want) {
			t.Errorf("merged queued digest lacks %q:\n%s", want, text)
		}
	}
	requireSupervisionEqual(t, len(assistantSendsTo(f, bg)), 1, "busy recipient received %d wakeups, want exactly 1")
}

func TestSupervisionBatchIntervalValidation(t *testing.T) {
	for _, test := range []struct {
		minutes int
		want    time.Duration
	}{{0, 0}, {45, 45 * time.Minute}, {1440, 1440 * time.Minute}, {-1, 0}, {1441, 0}} {
		v := Settings{SupervisionBatchMinutes: &test.minutes}
		if got := time.Duration(supervisionBatchMinutesOf(v)) * time.Minute; got != test.want {
			t.Errorf("%d minutes: got %v, want %v", test.minutes, got, test.want)
		}
	}
	requireSupervisionEqual(t, supervisionBatchMinutesOf(Settings{}), 0, "unset default = %d, want 0")
}
