//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// placeholderSends records session.send_once resumes sent to a task's agent.
type placeholderSends struct {
	mu       sync.Mutex
	sessions []string
	texts    []string
	ids      []string
	fail     bool
}

func (p *placeholderSends) answer(_ string, raw json.RawMessage) (any, error) {
	var in struct {
		SessionID string               `json:"session_id"`
		Text      string               `json:"text"`
		ID        string               `json:"client_msg_id"`
		Source    *proto.MessageSource `json:"message_source"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail {
		return nil, errors.New("node unreachable")
	}
	if in.Source == nil || in.Source.Kind != proto.SourceAutoContinue {
		return nil, fmt.Errorf("resume not marked as Persona's continuation: %+v", in.Source)
	}
	p.sessions = append(p.sessions, in.SessionID)
	p.texts = append(p.texts, in.Text)
	p.ids = append(p.ids, in.ID)
	return map[string]any{}, nil
}

func (p *placeholderSends) setFail(fail bool) {
	p.mu.Lock()
	p.fail = fail
	p.mu.Unlock()
}

func (p *placeholderSends) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.texts)
}

func (p *placeholderSends) snapshot() (sessions, texts, ids []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.sessions...), append([]string(nil), p.texts...), append([]string(nil), p.ids...)
}

// placeholderRound drives the task's agent through one working -> done turn with reply.
func placeholderRound(t *testing.T, s *Service, f *fakeHub, todo string, rev int64, turn, reply string) {
	t.Helper()
	before := workMark(s, todo)
	f.setItems(turnPage(turn, "", false)...)
	nodeListed(s, f, turnRow(proto.StatusWorking, rev, ""))
	startTaken(t, s, todo, before)
	f.setItems(turnPage(turn, reply, true)...)
	nodeListed(s, f, turnRow(proto.StatusDone, rev+1, reply))
}

func turnStateOf(s *Service, todo string) taskTurn {
	e, _ := s.turnOf(context.Background(), todo)
	return e
}

// A supervised agent that ends consecutive turns with only runtime placeholders while the task is open
// is resumed at most placeholderResumeMost times, never judged for them, and then its supervisor is
// woken once with sigInterrupted. A substantive answer afterwards is judged normally and resets the streak (#18675).
func TestPlaceholderTurnsResumeThenWakeSupervisor(t *testing.T) {
	s, f, todo := newSupervisedService(t)
	sends := &placeholderSends{}
	f.answerNode(DeviceSessionSendOnce, sends.answer)
	nodeListed(s, f, turnRow(proto.StatusIdle, 1, ""))
	s.superviseWatch(context.Background(), time.Now())

	replies := []string{"No response requested.", "[no content]"}
	for i := 1; i <= placeholderResumeMost; i++ {
		placeholderRound(t, s, f, todo.ID, int64(10*i), fmt.Sprintf("ph-%d", i), replies[(i-1)%len(replies)])
		waitFor(t, "the resume", func() bool { return sends.count() == i })
		stillTurns(t, "a resumed placeholder turn", turnCounts{}, s, todo.ID, f)
		e := turnStateOf(s, todo.ID)
		if e.State != turnPlaceholder || e.Placeholder == nil || e.Placeholder.Count != i || e.Placeholder.Resumes != i || e.Placeholder.Exhausted {
			t.Fatalf("round %d: ledger = %+v %+v", i, e, e.Placeholder)
		}
	}
	_, texts, ids := sends.snapshot()
	failSupervisionIf(t, ids[0] == ids[1], "two turns shared one send id: %v", ids)
	attempt := func(text string, n int) bool {
		return strings.Contains(text, fmt.Sprintf("%d/2", n)) || strings.Contains(text, fmt.Sprintf("%d of 2", n))
	}
	failSupervisionIf(t, !attempt(texts[0], 1) || !attempt(texts[1], 2), "resume does not state its attempt: %q", texts)

	// Budget is spent: no third resume, and the supervisor is woken once with sigInterrupted.
	placeholderRound(t, s, f, todo.ID, 40, "ph-3", "No response requested.")
	wantTurns(t, "the supervisor woken", turnCounts{messages: 1}, s, todo.ID, f)
	if n := sends.count(); n != placeholderResumeMost {
		t.Fatalf("%d resumes, want %d", n, placeholderResumeMost)
	}
	if e := turnStateOf(s, todo.ID); e.Placeholder == nil || e.Placeholder.Count != 3 || e.Placeholder.Resumes != 2 || !e.Placeholder.Exhausted ||
		e.Signal == nil || e.Signal.Kind != sigInterrupted {
		t.Fatalf("exhausted streak not kept: %+v %+v %+v", e, e.Placeholder, e.Signal)
	}
	// Replaying the same turn end neither resumes nor wakes the supervisor again.
	s.taskTurnEnded(context.Background(), "box", "s1")
	s.superviseWatch(context.Background(), time.Now())
	stillTurns(t, "the same end replayed", turnCounts{messages: 1}, s, todo.ID, f)

	// A substantive answer is judged as usual and resets the streak.
	placeholderRound(t, s, f, todo.ID, 50, "real-1", "Fixed the bug; PR https://github.com/example/repo/pull/901 merged.")
	wantTurns(t, "the real answer", turnCounts{receipts: 1, judgments: 1, messages: 2}, s, todo.ID, f)
	if e := turnStateOf(s, todo.ID); e.State != turnDone || e.Placeholder != nil {
		t.Fatalf("streak survived a real answer: %+v", e)
	}
	requireSupervisionEqual(t, sends.count(), placeholderResumeMost, "%d resumes after a real answer")
}

// A transient send failure does not swallow the resume budget: when the node recovers, the full 2-resume budget
// still applies before supervisor escalation (#18675).
func TestPlaceholderTransientFailureDoesNotSwallowBudgetThenRecovers(t *testing.T) {
	ctx := context.Background()
	s, f, todo := newSupervisedService(t)
	sends := &placeholderSends{fail: true}
	f.answerNode(DeviceSessionSendOnce, sends.answer)

	items1 := turnPage("ph-transient-1", "No response requested.", true)
	f.setItems(items1...)
	row1 := turnRow(proto.StatusDone, 10, "No response requested.")
	f.setSessions("box", row1)

	// First attempt fails transiently: deferred without consuming budget.
	requireSupervisionEqual(t, s.settleTurn(ctx, "box", "s1", ""), settleLater, "first transient failure = %v, want settleLater")
	if e := turnStateOf(s, todo.ID); e.State == turnPlaceholder || e.Placeholder != nil {
		t.Fatalf("transient failure wrongly recorded placeholder turn: %+v", e)
	}
	if sends.count() != 0 {
		t.Fatalf("sends = %d, want 0", sends.count())
	}

	// Node recovers: retry on the same turn succeeds as attempt 1/2.
	sends.setFail(false)
	requireSupervisionEqual(t, s.settleTurn(ctx, "box", "s1", ""), settleTaken, "recovered retry = %v, want settleTaken")
	if sends.count() != 1 {
		t.Fatalf("sends after recovery = %d, want 1", sends.count())
	}
	if e := turnStateOf(s, todo.ID); e.State != turnPlaceholder || e.Placeholder == nil || e.Placeholder.Resumes != 1 || e.Placeholder.Exhausted {
		t.Fatalf("after recovery: ledger = %+v %+v", e, e.Placeholder)
	}

	// Second consecutive placeholder turn still gets attempt 2/2.
	s.tasks.mu.Lock()
	s.tasks.working[todo.ID] = time.Now()
	s.tasks.mu.Unlock()
	items2 := turnPage("ph-transient-2", "[no content]", true)
	f.setItems(items2...)
	row2 := turnRow(proto.StatusDone, 20, "[no content]")
	f.setSessions("box", row2)
	requireSupervisionEqual(t, s.settleTurn(ctx, "box", "s1", ""), settleTaken, "second placeholder turn = %v, want settleTaken")
	if sends.count() != 2 {
		t.Fatalf("sends after second turn = %d, want 2", sends.count())
	}
	if e := turnStateOf(s, todo.ID); e.Placeholder == nil || e.Placeholder.Resumes != 2 || e.Placeholder.Exhausted {
		t.Fatalf("after second turn: ledger = %+v %+v", e, e.Placeholder)
	}
}

// Persistent transient send failures converge to exhausted escalation once placeholderSendFailMost is reached,
// rather than retrying silently forever (#18675).
func TestPlaceholderPersistentSendFailureWakesSupervisor(t *testing.T) {
	ctx := context.Background()
	s, f, todo := newSupervisedService(t)
	sends := &placeholderSends{fail: true}
	f.answerNode(DeviceSessionSendOnce, sends.answer)

	items := turnPage("ph-fail-1", "(no content)", true)
	f.setItems(items...)
	row := turnRow(proto.StatusDone, 10, "(no content)")
	f.setSessions("box", row)

	for i := 1; i < placeholderSendFailMost; i++ {
		if got := s.settleTurn(ctx, "box", "s1", ""); got != settleLater {
			t.Fatalf("attempt %d = %v, want settleLater", i, got)
		}
	}
	requireSupervisionEqual(t, s.settleTurn(ctx, "box", "s1", ""), settleTaken, "final failure attempt = %v, want settleTaken")
	wantTurns(t, "the supervisor woken", turnCounts{messages: 1}, s, todo.ID, f)
	if e := turnStateOf(s, todo.ID); e.Placeholder == nil || !e.Placeholder.Exhausted || !e.Placeholder.Unresumable ||
		e.Placeholder.Resumes != 0 || e.Signal == nil || e.Signal.Kind != sigInterrupted {
		t.Fatalf("failed resume not handed to supervisor: %+v %+v %+v", e, e.Placeholder, e.Signal)
	}
}

// Multi-agent tasks must confirm every non-superseded sibling is settled and never inject into a working or
// needs_you session; once all siblings settle, only the placeholder session is resumed (#18675).
func TestPlaceholderMultiAgentSiblingAndBusyTargetChecks(t *testing.T) {
	ctx := context.Background()
	s, f, todo := newSupervisedService(t)
	requireSupervisionOK(t, s.linkTodoAgent(ctx, todo.ID, "box", "s2", "sibling", "/code/app", "codex"))
	sends := &placeholderSends{}
	f.answerNode(DeviceSessionSendOnce, sends.answer)

	now := time.Now()
	s1Done := turnRow(proto.StatusDone, 20, "No response requested.")
	s1Done.UpdatedAt = now
	items := turnPage("ph-multi-1", "No response requested.", true)
	f.setItems(items...)

	// 1. Sibling s2 is working -> defer, 0 sends, 0 budget consumed.
	s2Working := proto.Session{SessionID: "s2", MachineID: "box", Cwd: "/code/app", Agent: "codex",
		Status: proto.StatusWorking, State: proto.StateWorking, Rev: 5, UpdatedAt: now.Add(-time.Second)}
	f.setSessions("box", s1Done, s2Working)
	requireSupervisionEqual(t, s.settleTurn(ctx, "box", "s1", ""), settleLater, "sibling working: settleTurn = %v, want settleLater")
	if sends.count() != 0 || turnStateOf(s, todo.ID).Placeholder != nil {
		t.Fatalf("sibling working consumed send or streak: sends=%d turn=%+v", sends.count(), turnStateOf(s, todo.ID))
	}

	// 2. Sibling s2 is needs_you -> defer, 0 sends, 0 budget consumed.
	s2Needs := s2Working
	s2Needs.Status = proto.StatusIdle
	s2Needs.State = proto.StateNeedsYou
	s2Needs.PendingInteractions = 1
	f.setSessions("box", s1Done, s2Needs)
	requireSupervisionEqual(t, s.settleTurn(ctx, "box", "s1", ""), settleLater, "sibling needs_you: settleTurn = %v, want settleLater")
	if sends.count() != 0 || turnStateOf(s, todo.ID).Placeholder != nil {
		t.Fatalf("sibling needs_you consumed send or streak: sends=%d turn=%+v", sends.count(), turnStateOf(s, todo.ID))
	}

	// 3. Target s1 itself is needs_you (direct call to placeholderTurnEnded) -> defer, 0 sends.
	s2Idle := s2Working
	s2Idle.Status = proto.StatusIdle
	s2Idle.State = proto.StateIdle
	s1Needs := s1Done
	s1Needs.State = proto.StateNeedsYou
	s1Needs.PendingInteractions = 1
	f.setSessions("box", s1Needs, s2Idle)
	end, _ := turnEndOf(items)
	since := workMark(s, todo.ID)
	if since.IsZero() {
		since = todo.CreatedAt
	}
	requireSupervisionEqual(t, s.placeholderTurnEnded(ctx, todoNow(s, todo.ID), s1Done, items, end, since), placeholderDefer, "target needs_you: placeholderTurnEnded = %v, want placeholderDefer")
	if sends.count() != 0 || turnStateOf(s, todo.ID).Placeholder != nil {
		t.Fatalf("target needs_you consumed send or streak: sends=%d turn=%+v", sends.count(), turnStateOf(s, todo.ID))
	}

	// 4. Both s1 and sibling s2 are settled -> resumes s1 only.
	f.setSessions("box", s1Done, s2Idle)
	requireSupervisionEqual(t, s.settleTurn(ctx, "box", "s1", ""), settleTaken, "all settled: settleTurn = %v, want settleTaken")
	sessions, _, _ := sends.snapshot()
	failSupervisionIf(t, len(sessions) != 1 || sessions[0] != "s1", "resumed sessions = %v, want [s1]", sessions)
}

// A stopped placeholder target goes through the guarded resumeAllowed + resumeAndSend path (never raw send_once);
// when resume is refused (e.g. user stop or supervision timeout), the count advances and converges immediately
// to exhausted sigInterrupted escalation without getting stuck (#18675).
func TestPlaceholderStoppedTargetGuardedResumeAndRefusalConvergence(t *testing.T) {
	t.Run("resumable stopped target uses guarded resume", func(t *testing.T) {
		ctx := context.Background()
		s, f, todo := newSupervisedService(t)
		sends := &placeholderSends{}
		f.answerNode(DeviceSessionSendOnce, sends.answer)

		var resumed []map[string]any
		f.answerNode(DeviceSessionStart, func(_ string, raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			resumed = append(resumed, p)
			return map[string]any{"session": proto.Session{SessionID: "s1", MachineID: "box", Status: proto.StatusWorking}}, nil
		})

		stopped := turnRow(proto.StatusDone, 10, "No response requested.")
		stopped.SourceKind = "codex_history"
		stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, Send: false, StopCause: proto.StopRestart}
		failSupervisionIf(t, !stoppedAgent(stopped), "expected test session to satisfy stoppedAgent")
		f.setItems(turnPage("ph-stop-ok", "No response requested.", true)...)
		f.setSessions("box", stopped)

		requireSupervisionEqual(t, s.settleTurn(ctx, "box", "s1", ""), settleTaken, "settleTurn = %v, want settleTaken")
		if sends.count() != 0 {
			t.Fatalf("raw send_once called %d times on stopped target, want 0", sends.count())
		}
		failSupervisionIf(t, len(resumed) != 1 || resumed[0]["resume_session_id"] != "s1" || resumed[0]["resume_automatic"] != true, "guarded resume params = %+v", resumed)
		if e := turnStateOf(s, todo.ID); e.State != turnPlaceholder || e.Placeholder == nil ||
			e.Placeholder.Count != 1 || e.Placeholder.Resumes != 1 || e.Placeholder.Exhausted {
			t.Fatalf("ledger after guarded resume = %+v %+v", e, e.Placeholder)
		}
	})

	for _, tc := range []struct {
		name  string
		cause proto.StopCause
	}{
		{"user stop refused", proto.StopUser},
		{"timeout stop refused", proto.StopTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, f, todo := newSupervisedService(t)
			sends := &placeholderSends{}
			f.answerNode(DeviceSessionSendOnce, sends.answer)
			starts := 0
			f.answerNode(DeviceSessionStart, func(string, json.RawMessage) (any, error) {
				starts++
				return map[string]any{}, nil
			})

			stopped := turnRow(proto.StatusDone, 10, "No response requested.")
			stopped.SourceKind = "codex_history"
			stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, Send: false, StopCause: tc.cause}
			f.setItems(turnPage("ph-stop-refused", "No response requested.", true)...)
			f.setSessions("box", stopped)

			requireSupervisionEqual(t, s.settleTurn(ctx, "box", "s1", ""), settleTaken, "settleTurn = %v, want settleTaken")
			if sends.count() != 0 || starts != 0 {
				t.Fatalf("refused stopped target triggered send=%d start=%d, want 0/0", sends.count(), starts)
			}
			wantTurns(t, "supervisor woken on refused resume", turnCounts{messages: 1}, s, todo.ID, f)
			e := turnStateOf(s, todo.ID)
			if e.State != turnPlaceholder || e.Placeholder == nil || e.Placeholder.Count != 1 || e.Placeholder.Resumes != 1 ||
				!e.Placeholder.Exhausted || !e.Placeholder.Unresumable || e.Signal == nil || e.Signal.Kind != sigInterrupted {
				t.Fatalf("refused resume did not advance count and converge to sigInterrupted: %+v %+v %+v", e, e.Placeholder, e.Signal)
			}
		})
	}
}

func TestPlaceholderTurnRecognition(t *testing.T) {
	open := func(mut func(*Todo)) Todo {
		td := Todo{ID: "t1", Supervision: &Supervision{DoneWhen: []string{"tests pass"},
			Criteria: []db.TodoCriterion{{Criterion: "tests pass", State: "pending"}}}}
		if mut != nil {
			mut(&td)
		}
		return td
	}
	baseRow := turnRow(proto.StatusDone, 10, "No response requested.")
	placeholder := turnPage("p", "No response requested.", true)
	now := time.Now()
	cases := []struct {
		name  string
		todo  Todo
		row   proto.Session
		items []proto.Item
		text  string
		want  bool
	}{
		{"open task", open(nil), baseRow, placeholder, "No response requested.", true},
		{"bracket placeholder", open(nil), baseRow, turnPage("p", "[no content]", true), "[no content]", true},
		{"paren placeholder", open(nil), baseRow, turnPage("p", "(no content)", true), "(no content)", true},
		{"in rework", open(func(td *Todo) { td.Supervision.State = reviewRework }), baseRow, placeholder, "No response requested.", true},
		{"agent progress", open(func(td *Todo) { td.Supervision.Progress = &TaskProgress{Kind: upReportProgress, At: now} }), baseRow, placeholder, "No response requested.", true},
		{"real answer", open(nil), baseRow, turnPage("p", "Tests pass now.", true), "Tests pass now.", false},
		{"prose mentioning placeholder", open(nil), baseRow, turnPage("p", "Fixed the bug; earlier the runtime emitted No response requested.", true), "Fixed the bug; earlier the runtime emitted No response requested.", false},
		{"clipped long reply", open(nil), baseRow, func() []proto.Item {
			items := turnPage("p", "No response requested.", true)
			items[1].FullSize = 4096
			return items
		}(), "No response requested.", false},
		{"full text is prose", open(nil), baseRow, placeholder, "Full reply contains actual work.", false},
		{"model turn error on row", open(nil), func() proto.Session {
			r := baseRow
			r.TurnError = "API Error: 529"
			return r
		}(), placeholder, "No response requested.", false},
		{"cutoff text", open(nil), baseRow, placeholder, "API Error: 529 overloaded", false},
		{"unsupervised", open(func(td *Todo) { td.Supervision = nil }), baseRow, placeholder, "No response requested.", false},
		{"closed", open(func(td *Todo) { td.DoneAt = &now }), baseRow, placeholder, "No response requested.", false},
		{"cancelled", open(func(td *Todo) { td.DoneAt = &now; td.DoneBy = db.DoneByCancelled }), baseRow, placeholder, "No response requested.", false},
		{"waits for review", open(func(td *Todo) { td.Supervision.State = reviewPending }), baseRow, placeholder, "No response requested.", false},
		{"waits for owner", open(func(td *Todo) { td.Supervision.State = reviewNeedsUser }), baseRow, placeholder, "No response requested.", false},
		{"user check", open(func(td *Todo) { td.Supervision.State = reviewUserCheck }), baseRow, placeholder, "No response requested.", false},
		{"parked", open(func(td *Todo) {
			td.Supervision.State = reviewParked
			td.Supervision.Reviews = []TaskReview{{At: now, Until: now.Add(time.Hour), Verdict: reviewParked}}
		}), baseRow, placeholder, "No response requested.", false},
		{"phase waiting", open(func(td *Todo) { td.Phase = assistantwire.TaskPhaseWaiting }), baseRow, placeholder, "No response requested.", false},
		{"agent reported done", open(func(td *Todo) { td.Supervision.Progress = &TaskProgress{Kind: upReportDone, At: now} }), baseRow, placeholder, "No response requested.", false},
		{"agent is blocked", open(func(td *Todo) { td.Supervision.Progress = &TaskProgress{Kind: upReportBlocked, At: now} }), baseRow, placeholder, "No response requested.", false},
		{"agent asked question", open(func(td *Todo) { td.Supervision.Progress = &TaskProgress{Kind: upReportQuestion, At: now} }), baseRow, placeholder, "No response requested.", false},
		{"every criterion met", open(func(td *Todo) { td.Supervision.Criteria[0].State = "met" }), baseRow, placeholder, "No response requested.", false},
		{"side conversation", open(nil), baseRow, func() []proto.Item {
			items := turnPage("p", "No response requested.", true)
			items[0].From = "other-peer"
			return items
		}(), "No response requested.", false},
	}
	for _, c := range cases {
		if got := placeholderTurn(c.todo, c.row, c.items, c.text); got != c.want {
			t.Errorf("%s: placeholderTurn = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPlaceholderStreakLifecycleCleanupAndConcurrency(t *testing.T) {
	at := time.Now().UTC()
	row := proto.Session{MachineID: "box", SessionID: "s1"}
	todo := Todo{ID: "t1"}
	first := nextPlaceholderStreak(todo, taskTurn{}, row, at)
	failSupervisionIf(t, first.Count != 1 || first.Resumes != 0 || !first.Since.Equal(at), "first = %+v", first)
	first.Resumes = 1
	prev := taskTurn{Machine: "box", Session: "s1", State: turnPlaceholder, Placeholder: first}
	if next := nextPlaceholderStreak(todo, prev, row, at.Add(time.Minute)); next.Count != 2 || next.Resumes != 1 || !next.Since.Equal(at) {
		t.Fatalf("consecutive = %+v", next)
	}
	done := prev
	done.State = turnDone
	if next := nextPlaceholderStreak(todo, done, row, at.Add(time.Minute)); next.Count != 1 || next.Resumes != 0 {
		t.Fatalf("a real turn in between kept the streak: %+v", next)
	}
	other := prev
	other.Session = "s2"
	if next := nextPlaceholderStreak(todo, other, row, at.Add(time.Minute)); next.Count != 1 || next.Resumes != 0 {
		t.Fatalf("another session's streak counted: %+v", next)
	}
	reopened := at.Add(30 * time.Second)
	todo.ReopenedAt = &reopened
	if next := nextPlaceholderStreak(todo, prev, row, at.Add(time.Minute)); next.Count != 1 || next.Resumes != 0 {
		t.Fatalf("a reopened task kept the old streak: %+v", next)
	}

	// Verify close, reopen and pruneTurns clear persisted placeholder state and failure counters safely under concurrency.
	ctx := context.Background()
	s, f, liveTodo := newSupervisedService(t)
	sends := &placeholderSends{}
	f.answerNode(DeviceSessionSendOnce, sends.answer)
	items := turnPage("ph-life-1", "No response requested.", true)
	f.setItems(items...)
	f.setSessions("box", turnRow(proto.StatusDone, 10, "No response requested."))
	requireSupervisionEqual(t, s.settleTurn(ctx, "box", "s1", ""), settleTaken, "settleTurn = %v, want settleTaken")
	if e := turnStateOf(s, liveTodo.ID); e.State != turnPlaceholder || e.Placeholder == nil {
		t.Fatalf("expected placeholder entry on ledger: %+v", e)
	}

	// Reopen invalidates streak without leaving stale placeholder state.
	s.clearPlaceholderState(ctx, liveTodo.ID, false)
	if e := turnStateOf(s, liveTodo.ID); e.State != turnBefore || e.Placeholder != nil {
		t.Fatalf("reopen clear left placeholder state: %+v", e)
	}

	// Close removes the placeholder ledger entry completely (and pruneTurns removes closed tasks too).
	s.commitPlaceholderTurn(ctx, liveTodo, row, items, turnClose{Key: "ph-life-2", At: at}, at, &placeholderStreak{Since: at, Count: 1, Resumes: 1})
	doneTrue := true
	requireSupervisionOK(t, supervisionEditError(s.editTodo(ctx, liveTodo.ID, db.TodoEdit{Done: &doneTrue})))
	if e, ok := s.turnOf(ctx, liveTodo.ID); ok {
		t.Fatalf("closing todo left placeholder entry on ledger: %+v", e)
	}

	// Concurrent state updates and cleanup must remain race-free.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			id := fmt.Sprintf("todo-race-%d", n%3)
			s.commitPlaceholderTurn(ctx, Todo{ID: id}, row, items, turnClose{Key: fmt.Sprintf("k-%d", n), At: at}, at, &placeholderStreak{Since: at, Count: 1, Resumes: 1})
			s.clearPlaceholderState(ctx, id, n%2 == 0)
			s.pruneTurns(ctx)
		}(i)
	}
	wg.Wait()
}

func TestGoldenPlaceholderReplyResumeLanguage(t *testing.T) {
	if got, want := prompts.RenderPlaceholderReplyResume("", 1, 2), prompts.RenderPlaceholderReplyResume(answerLanguage("zh-Hans"), 1, 2); got != want {
		t.Fatalf("empty language diverged from zh-Hans:\ngot:  %q\nwant: %q", got, want)
	}
	for locale, language := range map[string]string{"zh-Hans": answerLanguage("zh-Hans"), "en": answerLanguage("en"), "ja": answerLanguage("ja")} {
		text := prompts.RenderPlaceholderReplyResume(language, 1, 2)
		failSupervisionIf(t, !strings.Contains(text, "1/2") && !strings.Contains(text, "1 of 2"), "%s: attempt missing: %q", locale, text)
		golden(t, "placeholder_reply_resume."+locale, text)
	}
}
