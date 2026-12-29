//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func newRetractionTestTask(t *testing.T) (*Service, *fakeHub, Todo, TodoAgent) {
	t.Helper()
	st := planUpdateStore{&planMemStore{memStore: &memStore{}, plans: map[string]db.TaskPlanRow{}}}
	s, f := newQuietServiceOn(t, st)
	ctx := t.Context()
	todo, err := s.createTodo(ctx, "Retraction test task", "Verify cross-signal retraction", "conv1", "")
	requireSupervisionOK(t, err)
	requireSupervisionOK(t, s.superviseTodo(ctx, todo.ID, "conv1", []string{"Criteria met"}, 0))
	const sid = "worker-sess-1"
	f.setSessions("box", proto.Session{
		SessionID: sid, MachineID: "box", Cwd: "/code/app", Agent: "claude",
		Status: proto.StatusIdle, State: proto.StateUnread, UpdatedAt: time.Now(),
	})
	requireSupervisionOK(t, s.linkTodoAgent(ctx, todo.ID, "box", sid, "Retraction test task", "/code/app", "claude"))
	todo = todoNow(s, todo.ID)
	return s, f, todo, todo.Agents[0]
}

func TestSuperviseReportAgentSendSuppressesLateIdleSameTurn(t *testing.T) {
	for _, sendMode := range []string{"direct", "queued", "compact_after_turn"} {
		t.Run("pending_retracted/"+sendMode, func(t *testing.T) {
			s, f, todo, a := newRetractionTestTask(t)
			shortSupervise(t, s)
			s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			ctx := t.Context()
			f.setSessions(a.MachineID, proto.Session{
				SessionID: a.SessionID, MachineID: a.MachineID, Cwd: "/code/app", Agent: "claude",
				Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now(),
			})
			f.answerNode(DeviceSessionSend, func(_ string, _ json.RawMessage) (any, error) {
				switch sendMode {
				case "queued":
					return map[string]any{"queued": true}, nil
				case "compact_after_turn":
					return map[string]any{"compact_after_turn": true}, nil
				default:
					return map[string]any{"ok": true}, nil
				}
			})

			workStart := a.LinkedAt.Add(time.Microsecond)
			reportAt := a.LinkedAt.Add(2 * time.Microsecond)
			args, _ := json.Marshal(map[string]any{
				"kind": upReportBlocked, "text": "Need DB choice before continuing",
				"report_id": "11111111-1111-4111-8111-111111111111", "reported_at": reportAt,
			})
			if _, err := s.reportToSupervisor(ctx, a.MachineID, a.SessionID, args, reportAt); err != nil {
				t.Fatalf("reportToSupervisor: %v", err)
			}
			reportSlot := todo.ID + "|" + sigReport + ":" + upReportBlocked
			if got := storedSupervisePending(t, s)[reportSlot]; got.Todo != todo.ID {
				t.Fatalf("expected pending sigReport before agent_send, got %+v", storedSupervisePending(t, s))
			}

			if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
				"machine": a.MachineID, "session_id": a.SessionID, "text": "Use Postgres.",
			}); err != nil {
				t.Fatalf("agent_send (%s): %v", sendMode, err)
			}
			if got := storedSupervisePending(t, s); len(got) != 0 {
				t.Fatalf("agent_send (%s) left pending report un-retracted: %+v", sendMode, got)
			}

			// Late sigIdle for the same turn (work = workStart) arrives after supervisor agent_send.
			s.superviseJudged(ctx, todoNow(s, todo.ID), workStart, taskDoneCheck{Verdict: verdictNotDone, Reason: "stopped short"}, nil)
			s.signal(superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: workStart.UTC().Format(time.RFC3339Nano), Detail: "late same-turn idle"})

			s.superviseTimes = superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond}
			s.sendDigest(ctx)
			if notices := f.noticesTo("conv1"); len(notices) != 0 {
				t.Fatalf("late sigIdle after sigReport+agent_send (%s) woke supervisor: %q", sendMode, notices)
			}
		})
	}

	t.Run("delivered_report_then_agent_send_suppresses_late_idle", func(t *testing.T) {
		s, f, todo, a := newRetractionTestTask(t)
		s.stopSuperviseTimers()
		s.noReportHold = true
		setSuperviseTimings(s, superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond})
		ctx := t.Context()

		workStart := a.LinkedAt.Add(time.Microsecond)
		reportAt := a.LinkedAt.Add(2 * time.Microsecond)
		args, _ := json.Marshal(map[string]any{"kind": upReportQuestion, "text": "Deploy to staging or prod?"})
		if _, err := s.reportToSupervisor(ctx, a.MachineID, a.SessionID, args, reportAt); err != nil {
			t.Fatalf("reportToSupervisor: %v", err)
		}
		s.sendDigest(ctx)
		if notices := f.noticesTo("conv1"); len(notices) != 1 || !strings.Contains(notices[0], "signal="+sigReport) {
			t.Fatalf("expected initial report delivery, got %q", notices)
		}

		if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
			"machine": a.MachineID, "session_id": a.SessionID, "text": "Deploy to staging.",
		}); err != nil {
			t.Fatalf("agent_send: %v", err)
		}

		simulateSupervisionRestart(t, s)
		s.superviseTimes = superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond}
		s.superviseJudged(ctx, todoNow(s, todo.ID), workStart, taskDoneCheck{Verdict: verdictNotDone, Reason: "stopped on question"}, nil)
		s.sendDigest(ctx)
		if notices := f.noticesTo("conv1"); len(notices) != 1 {
			t.Fatalf("late sigIdle after delivered sigReport+agent_send re-woke supervisor: %q", notices)
		}
	})

	t.Run("delivered_report_without_agent_send_suppresses_late_idle_same_turn", func(t *testing.T) {
		s, f, todo, a := newRetractionTestTask(t)
		s.stopSuperviseTimers()
		s.noReportHold = true
		setSuperviseTimings(s, superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond})
		ctx := t.Context()

		workStart := a.LinkedAt.Add(time.Microsecond)
		reportAt := a.LinkedAt.Add(2 * time.Microsecond)
		args, _ := json.Marshal(map[string]any{"kind": upReportBlocked, "text": "Missing API credentials"})
		if _, err := s.reportToSupervisor(ctx, a.MachineID, a.SessionID, args, reportAt); err != nil {
			t.Fatalf("reportToSupervisor: %v", err)
		}
		s.sendDigest(ctx)
		if notices := f.noticesTo("conv1"); len(notices) != 1 {
			t.Fatalf("expected 1 report notice, got %d", len(notices))
		}

		simulateSupervisionRestart(t, s)
		s.superviseTimes = superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond}
		s.superviseJudged(ctx, todoNow(s, todo.ID), workStart, taskDoneCheck{Verdict: verdictNotDone, Reason: "blocked on credentials"}, nil)
		s.sendDigest(ctx)
		if notices := f.noticesTo("conv1"); len(notices) != 1 {
			t.Fatalf("late sigIdle for already-handled report turn re-woke supervisor: %q", notices)
		}
	})
}

func TestSuperviseIdleAgentSendSuppressesLateReportSameTurn(t *testing.T) {
	for _, sendMode := range []string{"direct", "queued", "compact_after_turn"} {
		t.Run("pending_idle_retracted/"+sendMode, func(t *testing.T) {
			s, f, todo, a := newRetractionTestTask(t)
			s.stopSuperviseTimers()
			s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			ctx := t.Context()
			f.answerNode(DeviceSessionSend, func(_ string, _ json.RawMessage) (any, error) {
				switch sendMode {
				case "queued":
					return map[string]any{"queued": true}, nil
				case "compact_after_turn":
					return map[string]any{"compact_after_turn": true}, nil
				default:
					return map[string]any{"ok": true}, nil
				}
			})

			workStart := a.LinkedAt.Add(time.Microsecond)
			idleAt := a.LinkedAt.Add(2 * time.Microsecond)
			s.signal(superviseSignal{
				Todo: todo.ID, Kind: sigIdle, Key: workStart.UTC().Format(time.RFC3339Nano),
				At: idleAt, Detail: "stopped short before directive",
			})
			if _, ok := storedSupervisePending(t, s)[todo.ID+"|"+sigIdle]; !ok {
				t.Fatal("expected pending sigIdle before agent_send")
			}

			if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
				"machine": a.MachineID, "session_id": a.SessionID, "text": "Finish step 2 and add tests.",
			}); err != nil {
				t.Fatalf("agent_send (%s): %v", sendMode, err)
			}
			if got := storedSupervisePending(t, s); len(got) != 0 {
				t.Fatalf("agent_send (%s) left sigIdle pending: %+v", sendMode, got)
			}

			// Late sigReport from the same turn (reported before directive) arrives after agent_send.
			lateArgs, _ := json.Marshal(map[string]any{
				"kind": upReportBlocked, "text": "Old turn blocker",
				"report_id": "22222222-2222-4222-8222-222222222222", "reported_at": idleAt,
			})
			if _, err := s.reportToSupervisor(ctx, a.MachineID, a.SessionID, lateArgs, idleAt); err != nil {
				t.Fatalf("late queued report should succeed without ErrReportPending retry loop: %v", err)
			}
			s.signal(superviseSignal{
				Todo: todo.ID, Kind: sigReport, Report: upReportQuestion,
				Key: idleAt.UTC().Format(time.RFC3339Nano), At: idleAt, Detail: "late question",
			})

			s.superviseTimes = superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond}
			s.sendDigest(ctx)
			if notices := f.noticesTo("conv1"); len(notices) != 0 {
				t.Fatalf("late sigReport after sigIdle+agent_send (%s) woke supervisor: %q", sendMode, notices)
			}
		})
	}

	t.Run("delivered_idle_then_agent_send_suppresses_late_report", func(t *testing.T) {
		s, f, todo, a := newRetractionTestTask(t)
		s.stopSuperviseTimers()
		setSuperviseTimings(s, superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond})
		ctx := t.Context()

		workStart := a.LinkedAt.Add(time.Microsecond)
		idleAt := a.LinkedAt.Add(2 * time.Microsecond)
		s.signal(superviseSignal{
			Todo: todo.ID, Kind: sigIdle, Key: workStart.UTC().Format(time.RFC3339Nano),
			At: idleAt, Detail: "Turn 1 stopped",
		})
		s.sendDigest(ctx)
		if notices := f.noticesTo("conv1"); len(notices) != 1 || !strings.Contains(notices[0], "signal="+sigIdle) {
			t.Fatalf("expected initial idle delivery, got %q", notices)
		}

		if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
			"machine": a.MachineID, "session_id": a.SessionID, "text": "Continue with fallback plan.",
		}); err != nil {
			t.Fatalf("agent_send: %v", err)
		}

		simulateSupervisionRestart(t, s)
		s.superviseTimes = superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond}
		lateArgs, _ := json.Marshal(map[string]any{"kind": upReportDone, "text": "Late turn 1 report"})
		if _, err := s.reportToSupervisor(ctx, a.MachineID, a.SessionID, lateArgs, idleAt); err != nil {
			t.Fatalf("reportToSupervisor: %v", err)
		}
		s.sendDigest(ctx)
		if notices := f.noticesTo("conv1"); len(notices) != 1 {
			t.Fatalf("late sigReport after delivered sigIdle+agent_send re-woke supervisor: %q", notices)
		}
	})

	t.Run("delivered_idle_without_agent_send_suppresses_late_report_same_turn", func(t *testing.T) {
		s, f, todo, a := newRetractionTestTask(t)
		s.stopSuperviseTimers()
		setSuperviseTimings(s, superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond})
		ctx := t.Context()

		workStart := a.LinkedAt.Add(time.Microsecond)
		idleAt := a.LinkedAt.Add(2 * time.Microsecond)
		s.signal(superviseSignal{
			Todo: todo.ID, Kind: sigIdle, Key: workStart.UTC().Format(time.RFC3339Nano),
			At: idleAt, Detail: "Turn 1 stopped",
		})
		s.sendDigest(ctx)
		if notices := f.noticesTo("conv1"); len(notices) != 1 {
			t.Fatalf("expected 1 idle notice, got %d", len(notices))
		}

		simulateSupervisionRestart(t, s)
		s.superviseTimes = superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond}
		lateAt := workStart.Add(500 * time.Nanosecond)
		lateArgs, _ := json.Marshal(map[string]any{"kind": upReportBlocked, "text": "Same-turn late report"})
		if _, err := s.reportToSupervisor(ctx, a.MachineID, a.SessionID, lateArgs, lateAt); err != nil {
			t.Fatalf("reportToSupervisor: %v", err)
		}
		s.sendDigest(ctx)
		if notices := f.noticesTo("conv1"); len(notices) != 1 {
			t.Fatalf("late sigReport for already-handled idle turn re-woke supervisor: %q", notices)
		}
	})
}

func TestSuperviseNewReportAfterAgentSendDeliveredNextTurn(t *testing.T) {
	t.Run("new_report_after_report_and_agent_send_even_with_same_text", func(t *testing.T) {
		s, f, todo, a := newRetractionTestTask(t)
		s.stopSuperviseTimers()
		s.noReportHold = true
		setSuperviseTimings(s, superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond})
		ctx := t.Context()

		// Turn 1: report delivered, supervisor responds via agent_send, late sigIdle suppressed.
		turn1Work := a.LinkedAt.Add(time.Microsecond)
		turn1ReportAt := a.LinkedAt.Add(2 * time.Microsecond)
		args1, _ := json.Marshal(map[string]any{"kind": upReportBlocked, "text": "Need fresh token"})
		if _, err := s.reportToSupervisor(ctx, a.MachineID, a.SessionID, args1, turn1ReportAt); err != nil {
			t.Fatalf("turn 1 report: %v", err)
		}
		s.sendDigest(ctx)
		if notices := f.noticesTo("conv1"); len(notices) != 1 {
			t.Fatalf("expected 1 notice for turn 1 report, got %d", len(notices))
		}

		if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
			"machine": a.MachineID, "session_id": a.SessionID, "text": "Refreshed token, retry now.",
		}); err != nil {
			t.Fatalf("agent_send: %v", err)
		}
		s.superviseJudged(ctx, todoNow(s, todo.ID), turn1Work, taskDoneCheck{Verdict: verdictNotDone, Reason: "late turn 1 idle"}, nil)
		s.sendDigest(ctx)
		if notices := f.noticesTo("conv1"); len(notices) != 1 {
			t.Fatalf("late turn 1 idle should be suppressed, got %q", notices)
		}

		// Turn 2: worker emits a genuinely NEW sigReport AFTER agent_send (even with the same message text).
		turn2ReportAt := time.Now().UTC().Add(50 * time.Millisecond)
		args2, _ := json.Marshal(map[string]any{"kind": upReportBlocked, "text": "Need fresh token"})
		if _, err := s.reportToSupervisor(ctx, a.MachineID, a.SessionID, args2, turn2ReportAt); err != nil {
			t.Fatalf("turn 2 report: %v", err)
		}
		s.sendDigest(ctx)
		if notices := f.noticesTo("conv1"); len(notices) != 2 || !strings.Contains(notices[1], "Need fresh token") {
			t.Fatalf("expected turn 2 report after agent_send to deliver, got %q", notices)
		}
	})

	t.Run("new_report_after_idle_and_agent_send_survives_delayed_working_hook", func(t *testing.T) {
		s, f, todo, a := newRetractionTestTask(t)
		s.stopSuperviseTimers()
		s.noReportHold = true
		setSuperviseTimings(s, superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond})
		ctx := t.Context()

		turn1Work := a.LinkedAt.Add(time.Microsecond)
		s.signal(superviseSignal{Todo: todo.ID, Kind: sigIdle, Key: turn1Work.UTC().Format(time.RFC3339Nano), At: a.LinkedAt.Add(2 * time.Microsecond), Detail: "Turn 1 stopped"})
		s.sendDigest(ctx)
		if notices := f.noticesTo("conv1"); len(notices) != 1 {
			t.Fatalf("expected 1 notice for turn 1 idle, got %d", len(notices))
		}

		if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
			"machine": a.MachineID, "session_id": a.SessionID, "text": "Run integration suite and report.",
		}); err != nil {
			t.Fatalf("agent_send: %v", err)
		}

		// Turn 2 emits a new report after agent_send, and delayed supervisedWorking fires before digest.
		turn2ReportAt := time.Now().UTC().Add(50 * time.Millisecond)
		args2, _ := json.Marshal(map[string]any{"kind": upReportDone, "text": "Integration suite passed"})
		if _, err := s.reportToSupervisor(ctx, a.MachineID, a.SessionID, args2, turn2ReportAt); err != nil {
			t.Fatalf("turn 2 report: %v", err)
		}
		s.supervisedWorking(ctx, todoNow(s, todo.ID))

		s.sendDigest(ctx)
		notices := f.noticesTo("conv1")
		failSupervisionIf(t, len(notices) != 2 || !strings.Contains(notices[1], "Integration suite passed"), "expected turn 2 sigReport to deliver after agent_send + delayed supervisedWorking, got %q", notices)
	})
}

func TestSuperviseWorkingRetractsPendingAndQueuedReportsPreservingSpecialBlocks(t *testing.T) {
	s, f, todo, _ := newRetractionTestTask(t)
	s.stopSuperviseTimers()
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	presenceTimes(t, 0, 0)
	ownerTurnTimes(t, 0, 0)
	ctx := t.Context()

	now := time.Now().UTC()
	oldReport := superviseSignal{
		Todo: todo.ID, Kind: sigReport, Report: upReportBlocked,
		Key: now.Add(-2 * time.Second).Format(time.RFC3339Nano), At: now.Add(-2 * time.Second),
		Detail: "old turn blocked report",
	}
	queuedQuestion := superviseSignal{
		Todo: todo.ID, Kind: sigReport, Report: upReportQuestion,
		Key: now.Add(-time.Second).Format(time.RFC3339Nano), At: now.Add(-time.Second),
		Detail: "old turn queued question",
	}
	other := superviseSignal{
		Todo: todo.ID, Kind: sigStalled, Key: "unrelated-stall", At: now, Detail: "unrelated stall control",
	}
	association := superviseSignal{
		Todo: todo.ID, Kind: sigReport, Report: upReportBlocked,
		Key: "rejected-association", At: now, DeliveryAssociationPR: artifactPR,
		Detail: "Association repair still required",
	}

	s.signal(oldReport)
	s.signal(association)
	if !s.queueDigest("conv1", relayMsg{Tool: superviseTool, Text: queuedQuestion.Detail + "; " + other.Detail, At: now},
		[]superviseSignal{queuedQuestion, other}, now, time.Time{}) {
		t.Fatal("failed to queue mixed digest with old sigReport")
	}

	s.supervisedWorking(ctx, todoNow(s, todo.ID))
	simulateSupervisionRestart(t, s)

	for _, msg := range queuedRelays(s, "conv1") {
		failSupervisionIf(t, strings.Contains(msg.Text, queuedQuestion.Detail), "working left old queued sigReport behind: %+v", msg)
	}
	pending := storedSupervisePending(t, s)
	if _, hasOld := pending[oldReport.id()]; hasOld {
		t.Fatalf("working left old pending sigReport in durable outbox: %+v", pending)
	}
	if _, hasQueuedQ := pending[queuedQuestion.id()]; hasQueuedQ {
		t.Fatalf("working regathered retracted queued sigReport: %+v", pending)
	}
	if got := pending[association.id()]; got.DeliveryAssociationPR != artifactPR {
		t.Fatalf("working retracted non-turn delivery association sigReport: %+v", pending)
	}
	if got := pending[other.id()]; got.Key != other.Key {
		t.Fatalf("working dropped unrelated mixed-digest sibling: %+v", pending)
	}

	idle := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	s.drainRelays("server", []proto.Session{idle})
	s.superviseTimes = superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond}
	s.sendDigest(ctx)

	got := strings.Join(f.noticesTo("conv1"), "\n")
	failSupervisionIf(t, strings.Contains(got, oldReport.Detail) || strings.Contains(got, queuedQuestion.Detail), "delivered retracted sigReport after working: %s", got)
	failSupervisionIf(t, !strings.Contains(got, association.Detail) || !strings.Contains(got, other.Detail), "missing preserved association/control signal after working: %s", got)
}

func TestSuperviseCrossSignalDedupSameAndSeparateBatches(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	t.Run("same_batch_preserves_report_and_idle", func(t *testing.T) {
		s, _ := newQuietServiceOn(t, &memStore{})
		workAt := now
		repAt := now.Add(time.Second)
		rep := superviseSignal{Todo: "todo_pair", Kind: sigReport, Report: upReportDone, Key: repAt.Format(time.RFC3339Nano), At: repAt}
		idle := superviseSignal{Todo: "todo_pair", Kind: sigIdle, Key: workAt.Format(time.RFC3339Nano), At: repAt.Add(time.Second)}
		out, kept, _, err := s.reserveSupervision(ctx,
			[]prompts.SuperviseEntry{{ID: rep.Todo, Kind: sigReport, Report: upReportDone}, {ID: idle.Todo, Kind: sigIdle}},
			[]superviseSignal{rep, idle}, repAt.Add(2*time.Second))
		if err != nil || len(out) != 2 || len(kept) != 2 {
			t.Fatalf("expected both report and idle in same batch, got len(out)=%d len(kept)=%d err=%v", len(out), len(kept), err)
		}
	})

	t.Run("separate_batches_suppress_late_sibling_same_turn", func(t *testing.T) {
		s, _ := newQuietServiceOn(t, &memStore{})
		workAt := now
		repAt := now.Add(time.Second)
		rep := superviseSignal{Todo: "todo_r2i", Kind: sigReport, Report: upReportBlocked, Key: repAt.Format(time.RFC3339Nano), At: repAt}
		if out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{{ID: rep.Todo, Kind: sigReport, Report: upReportBlocked, Last: "blocked"}}, []superviseSignal{rep}, repAt); err != nil || len(out) != 1 {
			t.Fatalf("initial report reserve failed: len=%d err=%v", len(out), err)
		}
		lateIdle := superviseSignal{Todo: "todo_r2i", Kind: sigIdle, Key: workAt.Format(time.RFC3339Nano), At: repAt.Add(5 * time.Second)}
		if out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{{ID: lateIdle.Todo, Kind: sigIdle, Last: "stopped"}}, []superviseSignal{lateIdle}, repAt.Add(5*time.Second)); err != nil || len(out) != 0 {
			t.Fatalf("late idle for same turn should be suppressed by prior report: len=%d err=%v", len(out), err)
		}

		// Reverse order: sigIdle first, then late sigReport for same turn is suppressed, while next-turn sigReport passes.
		idleWork := now
		idleEnd := now.Add(2 * time.Second)
		idle := superviseSignal{Todo: "todo_i2r", Kind: sigIdle, Key: idleWork.Format(time.RFC3339Nano), At: idleEnd}
		if out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{{ID: idle.Todo, Kind: sigIdle, Last: "stopped"}}, []superviseSignal{idle}, idleEnd); err != nil || len(out) != 1 {
			t.Fatalf("initial idle reserve failed: len=%d err=%v", len(out), err)
		}
		lateRepAt := idleWork.Add(time.Second)
		lateRep := superviseSignal{Todo: "todo_i2r", Kind: sigReport, Report: upReportBlocked, Key: lateRepAt.Format(time.RFC3339Nano), At: lateRepAt}
		if out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{{ID: lateRep.Todo, Kind: sigReport, Report: upReportBlocked, Last: "old block"}}, []superviseSignal{lateRep}, idleEnd.Add(time.Second)); err != nil || len(out) != 0 {
			t.Fatalf("late report for same turn should be suppressed by prior idle: len=%d err=%v", len(out), err)
		}
		nextRepAt := idleEnd.Add(5 * time.Second)
		nextRep := superviseSignal{Todo: "todo_i2r", Kind: sigReport, Report: upReportBlocked, Key: nextRepAt.Format(time.RFC3339Nano), At: nextRepAt}
		if out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{{ID: nextRep.Todo, Kind: sigReport, Report: upReportBlocked, Last: "new block"}}, []superviseSignal{nextRep}, nextRepAt); err != nil || len(out) != 1 {
			t.Fatalf("new report after handled idle should pass: len=%d err=%v", len(out), err)
		}
	})
}
