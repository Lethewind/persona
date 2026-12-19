package assistant

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// This sanitized fixture preserves the assignment, stop, reply-notice, and unanswered-decision ordering of the drill.
func TestSupervisorFollowUpDecisionQuestionAfterReplyNotice(t *testing.T) {
	var fixture struct {
		AssignedAt    time.Time `json:"assigned_at"`
		StoppedAt     time.Time `json:"stopped_at"`
		ReplyNoticeAt time.Time `json:"reply_notice_at"`
		ReviewedAt    time.Time `json:"reviewed_at"`
		CheckAt       time.Time `json:"check_at"`
		Questions     []string  `json:"questions"`
	}
	raw, err := os.ReadFile("testdata/supervisor_follow_up_decision.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, question := range fixture.Questions {
		t.Run(question, func(t *testing.T) {
			v := &Supervision{Supervisor: "parent", Reviews: []TaskReview{{At: fixture.ReviewedAt}}}
			v.recordAssignment("box", "worker-b", fixture.AssignedAt)
			todo := Todo{ID: "todo_decision_question", Supervision: supervisionFromRow(v.row("todo_decision_question")), Agents: []TodoAgent{{MachineID: "box", SessionID: "worker-b"}}}
			worker := proto.Session{MachineID: "box", SessionID: "worker-b", Status: proto.StatusDone, UpdatedAt: fixture.StoppedAt, LastText: question, AwaitsReply: false}
			s, _ := newQuietService(t)
			s.stopSuperviseTimers()
			// A delivered reply notice is not a task review or an answer to the worker's decision request.
			reply := superviseSignal{Todo: todo.ID, Kind: sigAgentSendReplies, To: "parent", Key: "reply-notice"}
			if out, _, _, err := s.reserveSupervision(t.Context(), []prompts.SuperviseEntry{{ID: todo.ID, Kind: reply.Kind}}, []superviseSignal{reply}, fixture.ReplyNoticeAt); err != nil || len(out) != 1 {
				t.Fatalf("reply notice: %d, %v", len(out), err)
			}
			before := fixture.StoppedAt.Add(15*time.Minute - time.Nanosecond)
			for _, g := range watchSignals(todo, []proto.Session{worker}, before) {
				if g.supervisorFollowUp() {
					t.Fatal("decision question woke before fifteen quiet minutes")
				}
			}
			signals := watchSignals(todo, []proto.Session{worker}, fixture.CheckAt)
			if len(signals) != 1 || !signals[0].supervisorFollowUp() || signals[0].Session != worker.SessionID {
				t.Fatalf("unanswered decision lost after reply notice: %+v", signals)
			}
			g := signals[0]
			if !g.immediate() || supervisionTriageEligible(g) || turnSignalKind(g) || defaultRelayTimings().routineSupervisionSuppressed(todo, g, fixture.CheckAt) {
				t.Fatal("decision question was delayed, triaged, judged, or muted")
			}
			if out, _, _, err := s.reserveSupervision(t.Context(), []prompts.SuperviseEntry{{ID: todo.ID, Kind: g.Kind, AgentID: g.Session, Last: worker.LastText}}, signals, fixture.CheckAt); err != nil || len(out) != 1 {
				t.Fatalf("reply notification suppressed later follow-up: %d, %v", len(out), err)
			}
		})
	}
}

func TestSupervisorFollowUpWorkersAndAssignmentsAreIndependent(t *testing.T) {
	now := time.Now().UTC()
	assigned := now.Add(-20 * time.Minute)
	v := &Supervision{Supervisor: "parent"}
	v.recordAssignment("box", "worker-a", assigned)
	v.recordAssignment("box", "worker-b", assigned.Add(time.Second))
	v.recordAssignment("box", "worker-recent", now.Add(-5*time.Minute))
	todo := Todo{ID: "todo_independent_waiters", Supervision: v}
	agents := []proto.Session{
		{MachineID: "box", SessionID: "worker-a", Status: proto.StatusDone, UpdatedAt: assigned.Add(time.Minute), LastText: "Waiting for the supervisor to decide."},
		{MachineID: "box", SessionID: "worker-recent", Status: proto.StatusDone, UpdatedAt: now.Add(-4 * time.Minute), LastText: "Waiting for the supervisor to decide."},
		{MachineID: "box", SessionID: "worker-b", Status: proto.StatusDone, UpdatedAt: assigned.Add(time.Minute), LastText: "Waiting for the supervisor to decide."},
	}
	for _, c := range agents {
		todo.Agents = append(todo.Agents, TodoAgent{MachineID: c.MachineID, SessionID: c.SessionID})
	}
	signals := watchSignals(todo, agents, now)
	if len(signals) != 2 || signals[0].Session != "worker-a" || signals[1].Session != "worker-b" {
		t.Fatalf("first worker hid another overdue worker or woke a fresh assignment: %+v", signals)
	}
	st := &memStore{}
	reserve := func(s *Service, gs []superviseSignal, at time.Time) []superviseSignal {
		t.Helper()
		if err := s.ensureTodosLoaded(t.Context()); err != nil {
			t.Fatal(err)
		}
		s.todos.mu.Lock()
		s.todos.todos[todo.ID] = &todo
		s.todos.mu.Unlock()
		entries := make([]prompts.SuperviseEntry, len(gs))
		rendered := map[[2]string]string{}
		for i, g := range gs {
			entries[i] = prompts.SuperviseEntry{ID: todo.ID, Kind: g.Kind, AgentID: g.Session, Last: "Waiting for the supervisor to decide."}
			key, _ := digestFingerprint(entries[i], g)
			rendered[[2]string{g.id(), g.Key}] = key
		}
		_, kept, _, err := s.reserveSupervision(t.Context(), entries, gs, at)
		if err != nil {
			t.Fatal(err)
		}
		s.supervise.mu.Lock()
		s.ackSupervisionDedupLocked(t.Context(), kept, rendered)
		s.supervise.mu.Unlock()
		return kept
	}
	s, _ := newQuietServiceOn(t, st)
	if kept := reserve(s, signals[:1], now); len(kept) != 1 {
		t.Fatal("first worker was not delivered")
	}
	if kept := reserve(s, watchSignals(todo, agents, now), now.Add(time.Second)); len(kept) != 1 || kept[0].Session != "worker-b" {
		t.Fatalf("acknowledged first worker hid the second: %+v", kept)
	}
	restarted, _ := newQuietServiceOn(t, st)
	todo.Supervision = supervisionFromRow(v.row(todo.ID))
	if kept := reserve(restarted, watchSignals(todo, agents, now), now.Add(time.Minute)); len(kept) != 0 {
		t.Fatalf("restart repeated acknowledged assignments: %+v", kept)
	}
	// The same words under a new assignment need their own follow-up, independently of the other worker's receipt.
	todo.Supervision.recordAssignment("box", "worker-b", now.Add(2*time.Minute))
	agents[2].UpdatedAt = now.Add(3 * time.Minute)
	if kept := reserve(restarted, watchSignals(todo, agents, now.Add(19*time.Minute)), now.Add(19*time.Minute)); len(kept) != 2 || kept[0].Session != "worker-recent" || kept[1].Session != "worker-b" || kept[1].Key == signals[1].Key {
		t.Fatalf("newly overdue worker or new assignment was suppressed: %+v", kept)
	}
	if kept := reserve(restarted, watchSignals(todo, agents, now.Add(20*time.Minute)), now.Add(20*time.Minute)); len(kept) != 0 {
		t.Fatalf("same assignment repeated: %+v", kept)
	}
}

func TestSupervisorFollowUpDoesNotTreatCompletedDecisionAsARequest(t *testing.T) {
	now := time.Now()
	v := &Supervision{Supervisor: "parent"}
	v.recordAssignment("box", "worker", now.Add(-time.Hour))
	// i18n-ignore: literal worker-output fixtures, not user-facing application strings.
	for _, text := range []string{"主管已经决定继续，工作已完成。", "请主管查看已经完成的结果。"} {
		todo := Todo{ID: "todo_completed_decision", Supervision: v}
		worker := proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusDone, UpdatedAt: now.Add(-time.Hour), LastText: text}
		for _, g := range watchSignals(todo, []proto.Session{worker}, now) {
			if g.supervisorFollowUp() {
				t.Fatalf("completed decision mistaken for outstanding approval: %s", text)
			}
		}
	}
}

func TestSupervisorFollowUpSurvivesUserCheckAndRestart(t *testing.T) {
	now := time.Now().UTC()
	assigned := now.Add(-20 * time.Minute)
	for _, state := range []string{"", reviewUserCheck, reviewPending} {
		t.Run(state, func(t *testing.T) {
			v := &Supervision{State: state, Supervisor: "parent", Reviews: []TaskReview{{At: assigned.Add(-time.Hour), Verdict: reviewAccepted, UserCheck: true}}}
			v.recordAssignment("box", "worker", assigned)
			todo := Todo{ID: "todo_followup", Supervision: v, Agents: []TodoAgent{{MachineID: "box", SessionID: "worker"}}}
			// Round-trip through the actual persistence adapter, with no in-memory send-wait tracker or report.
			todo.Supervision = supervisionFromRow(v.row(todo.ID))
			worker := proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusDone, State: proto.StateUnread, UpdatedAt: assigned.Add(time.Minute), LastText: "Waiting for the supervisor to decide."}
			for _, g := range watchSignals(todo, []proto.Session{worker}, assigned.Add(15*time.Minute)) {
				if strings.HasPrefix(g.Key, "supervisor-follow-up:") {
					t.Fatalf("early wake: %+v", g)
				}
			}
			signals := watchSignals(todo, []proto.Session{worker}, now)
			if len(signals) != 1 || signals[0].Kind != sigIdle {
				t.Fatalf("missing decision wake: %+v", signals)
			}
			if supervisionTriageEligible(signals[0]) || !signals[0].immediate() || turnSignalKind(signals[0]) {
				t.Fatal("decision backstop treated as routine or a judged turn")
			}
			if defaultRelayTimings().routineSupervisionSuppressed(todo, signals[0], now) {
				t.Fatal("follow-up wake muted")
			}
			if todo.Supervision.State != state {
				t.Fatal("owner verification changed")
			}
			worker.Status = proto.StatusWorking
			for _, g := range watchSignals(todo, []proto.Session{worker}, now) {
				if strings.HasPrefix(g.Key, "supervisor-follow-up:") {
					t.Fatal("woke active worker")
				}
			}
		})
	}
}

func TestSupervisorFollowUpDoesNotNagReviewedWork(t *testing.T) {
	now := time.Now().UTC()
	v := &Supervision{State: reviewUserCheck, Reviews: []TaskReview{{At: now.Add(-time.Hour), UserCheck: true}}}
	v.recordAssignment("box", "worker", now.Add(-2*time.Hour))
	todo := Todo{ID: "todo_reviewed", Supervision: v, Agents: []TodoAgent{{MachineID: "box", SessionID: "worker"}}}
	worker := proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusDone, UpdatedAt: now.Add(-90 * time.Minute), LastText: "Waiting for supervisor"}
	if signals := watchSignals(todo, []proto.Session{worker}, now); len(signals) != 0 {
		t.Fatalf("reviewed owner wait woke: %+v", signals)
	}
}

func TestProposalAcceptanceReceiptRemindsFollowThrough(t *testing.T) {
	s, f, todo, _, _ := conclusionServiceOn(t, nil, false)
	waitsForReview(t, s, f, todo.ID, "A proposal is ready to inspect.")
	receipt := reviewTask(t, s, todo.ID, map[string]any{"verdict": "accepted", "user_check": true, "note": "Proposal reviewed", "checks": completeReviewChecks(todoNow(s, todo.ID))})
	if !strings.Contains(receipt, "落地") && !strings.Contains(receipt, "implementation child") && !strings.Contains(receipt, "実装") {
		t.Fatalf("acceptance omitted follow-through: %s", receipt)
	}
	todo = todoNow(s, todo.ID)
	if todo.Supervision.State != reviewUserCheck {
		t.Fatal("acceptance changed")
	}
	for _, language := range []string{"English", "日本語", ""} {
		if text := prompts.RenderProposalAcceptance(language); strings.TrimSpace(text) == "" {
			t.Fatal("missing proposal reminder")
		}
	}
}

func TestFreshUserCheckJudgmentStillWakesSupervisor(t *testing.T) {
	s, _, todo := acceptedForUserCheck(t)
	s.stopSuperviseTimers()
	work := time.Now().Add(time.Second)
	s.applyTaskDone(t.Context(), todo, work, true, taskDoneCheck{Verdict: verdictWaiting, Reason: "Awaiting supervisor decision"}, nil)
	if g, ok := pendingSuperviseSignal(s, todo.ID, sigIdle); !ok || defaultRelayTimings().routineSupervisionSuppressed(todo, g, work) {
		t.Fatalf("fresh work lost: %+v, %v", g, ok)
	}
	if cur := todoNow(s, todo.ID); cur.Supervision.State != reviewUserCheck || cur.DoneAt != nil {
		t.Fatal("fresh reply settled owner verification")
	}
}

func TestWorkerReportReceiptSurvivesManagerRestart(t *testing.T) {
	store := taskRecoveryDatabase(t)
	s, f := newQuietServiceOn(t, store)
	s.stopSuperviseTimers()
	row := proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app"}
	f.setSessions("box", row)
	if _, err := runJSON(t, s, "conv1", "agent_supervise", map[string]any{"machine": "box", "session_id": "worker", "done_when": []string{"Investigate"}}); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"kind": "progress", "text": "Investigation ready", "report_id": "11111111-1111-4111-8111-111111111111", "reported_at": time.Now().UTC()})
	s.taskSpaces.mu.Lock()
	locksBefore := len(s.taskSpaces.locks)
	s.taskSpaces.mu.Unlock()
	first, err := s.reportToSupervisor(t.Context(), "box", "worker", args, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.taskSpaces.mu.Lock()
	if len(s.taskSpaces.locks) != locksBefore {
		t.Fatalf("report UUID retained a task-space lock: before=%d after=%d", locksBefore, len(s.taskSpaces.locks))
	}
	s.taskSpaces.mu.Unlock()
	// A fresh manager has no in-memory rate counter or pending reports. The database receipt still acknowledges it.
	next := newServiceOn(t, f, store)
	next.id = s.id
	next.stopSuperviseTimers()
	if err := next.ensureTodosLoaded(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= reportLimit; i++ {
		second, err := next.reportToSupervisor(t.Context(), "box", "worker", args, time.Now().Add(time.Minute))
		if err != nil || second != first {
			t.Fatalf("replay %d: %q %v; want %q", i, second, err, first)
		}
	}
}

func TestAgentSendWithoutTaskWakesDuringUserCheck(t *testing.T) {
	s, f, todo := acceptedForUserCheck(t)
	s.stopSuperviseTimers()
	if err := s.linkTodoAgent(t.Context(), todo.ID, "box", "worker-follow-up", "Follow-up investigator", "/code/app", "codex"); err != nil {
		t.Fatal(err)
	}
	a := lastAgent(todoNow(s, todo.ID))
	row := agentSendWakeSession(a.SessionID, "Follow-up investigator")
	row.MachineID = a.MachineID
	f.setSessions(a.MachineID, row)
	if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{"machine": a.MachineID, "session_id": a.SessionID, "text": "Investigate this follow-up, then wait for my decision."}); err != nil {
		t.Fatal(err)
	}
	row.Status = proto.StatusDone
	row.State = proto.StateUnread
	row.Rev++
	row.UpdatedAt = time.Now().Add(time.Second)
	s.noteAgentSendReplyObserved(a.MachineID, row, row.UpdatedAt)
	wake := expectAgentSendWake(t, s, "conv1", todo.ID)
	if defaultRelayTimings().routineSupervisionSuppressed(todo, wake, row.UpdatedAt) {
		t.Fatal("fresh reply muted by user_check")
	}
	current := todoNow(s, todo.ID)
	if current.Supervision.State != reviewUserCheck || current.DoneAt != nil {
		t.Fatal("follow-up changed the owner acceptance")
	}
	if w := current.Supervision.ownerSessionWork(a.MachineID, a.SessionID); w == nil || w.AssignedAt.IsZero() {
		t.Fatal("follow-up assignment not persisted for restart backstop")
	}
}

func TestSupervisorWaitWithoutPriorReportOrFollowUp(t *testing.T) {
	now := time.Now().UTC()
	todo := Todo{ID: "todo_initial", Supervision: &Supervision{Supervisor: "parent"}, Agents: []TodoAgent{{MachineID: "box", SessionID: "worker", LinkedAt: now.Add(-time.Hour)}}}
	worker := proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusDone, UpdatedAt: now.Add(-16 * time.Minute), LastText: "Awaiting your approval before changing anything."}
	signals := watchSignals(todo, []proto.Session{worker}, now)
	if len(signals) != 1 || !signals[0].supervisorFollowUp() {
		t.Fatalf("initial stopped worker lost: %+v", signals)
	}
}
