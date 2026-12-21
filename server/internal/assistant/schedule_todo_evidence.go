package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/decisionbrief"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// What a linked schedule's progress check counts besides an Agent's words, a criterion's state and an explicit
// progress report: the work an Agent does with tools (#11587). A tool call made since the last check is work unless it
// waits, polls or checks CI (supervisepure.ActivityCall), or repeats a call seen before (in its turn at the last check, or earlier
// since then). An Agent that keeps reading, running and editing is working before it writes a word; one that only
// sleeps, polls or runs the same command again is not. The calls come from the same read of each Agent's latest turn
// as its words. The snapshot keeps that turn's distinct calls (hashed, scheduleCallsKept of them) so the next check
// can tell a repeat, and when it was read, so the next check can tell a new call by its time.

// scheduleCalls are the tool calls in items (an Agent's latest turn), in order.
func scheduleCalls(items []proto.Item) []schedule.ScheduleToolCall {
	var out []schedule.ScheduleToolCall
	for _, it := range items {
		if it.Role != "assistant" || it.Kind != proto.KindToolUse || it.ToolName == "" {
			continue
		}
		out = append(out, schedule.NewScheduleToolCall(it.TS, scheduleCallKey(it.ToolName, it.ToolInput),
			supervisepure.ActivityCall(transcript.Activity(it.ToolName, it.ToolInput)) == supervisepure.CallWait))
	}
	return out
}

// scheduleCallKey names a call by what it does: its tool and its input.
func scheduleCallKey(name string, input []byte) string {
	return evidenceHash([]any{name, string(input)})[:16]
}

func (s *Service) validateScheduleTodo(ctx context.Context, self string, id *string) error {
	if id == nil || strings.TrimSpace(*id) == "" {
		return nil
	}
	if self == "" {
		return errors.New("a supervising conversation is required for todo_id")
	}
	*id = strings.TrimSpace(*id)
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	t, ok := s.todoNow(*id)
	t = s.withBrief(t)
	if !ok || !scheduledTodoOpen(t) {
		return errors.New("todo_id must name an open, supervised to-do")
	}
	if t.Origin != self && t.Supervision.Supervisor != self && !s.isMain(ctx, self) &&
		!s.backgroundSupervises(ctx, self, t) && !s.mayReviewForLeader(ctx, self, t) {
		return errors.New("this conversation does not supervise todo_id")
	}
	return nil
}

func scheduledTodoOpen(t Todo) bool {
	if t.DoneAt != nil || t.CancelledAt != nil || t.Supervision == nil {
		return false
	}
	for _, step := range t.Lineage {
		if step.TodoID == t.ID && step.SupersededBy != "" {
			return false
		}
	}
	return true
}

func evidenceHash(v any) string {
	b, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (s *Service) scheduledTodoSnapshot(ctx context.Context, task schedule.Task, run schedule.ScheduleRun) (schedule.ScheduleTodoSnapshot, bool) {
	// Read before the turns are: a call made while they are read is in them, or comes after this time.
	out := schedule.ScheduleTodoSnapshot{Answers: map[string]string{}, Criteria: map[string]string{}, At: time.Now().UTC()}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		out.Unknown, out.GlobalUnknown = true, true
		return out, true
	}
	t, ok := s.todoNow(task.TodoID)
	t = s.withBrief(t)
	if !ok || !scheduledTodoOpen(t) {
		return out, false
	}
	out.Waiting = t.WaitingKind // a keep_waiting schedule's hold needs an external wait (schedule package, stall_policy)
	for _, c := range t.Supervision.Criteria {
		out.Criteria[c.Criterion] = c.State
	}
	if p := t.Supervision.Progress; p != nil && p.Kind == upReportProgress {
		out.Report = evidenceHash([]any{p.Text, p.Detail, p.Step, p.Steps})
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var origins map[string]shownOrigin
	if len(t.Agents) > 0 {
		var read bool
		origins, read = s.conversationOrigins()
		if !read {
			out.Unknown, out.GlobalUnknown = true, true
			out.Unreadable = map[string]bool{}
			for _, a := range t.Agents {
				out.Unreadable[evidenceHash([2]string{a.MachineID, a.SessionID})] = true
			}
			return out, true
		}
	}
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil ||
			a.MachineID == run.MachineID && a.SessionID == run.SessionID ||
			a.MachineID == task.MachineID && a.SessionID == task.SessionID ||
			a.MachineID == task.RunMachineID && a.SessionID == task.RunSessionID {
			continue
		}
		if o := origins[a.SessionID]; o.machine == a.MachineID && o.origin == OriginTask && o.ref == task.ID {
			continue // Origin ownership outlives rotation, bounded run history and manager restarts.
		}
		items, read := s.lastTurnItems(ctx, a.MachineID, a.SessionID)
		key := evidenceHash([2]string{a.MachineID, a.SessionID})
		if !read {
			out.Unknown = true
			if out.Unreadable == nil {
				out.Unreadable = map[string]bool{}
			}
			out.Unreadable[key] = true
			continue
		}
		_, answer := turnread.Exchange(items)
		if answer != "" && !schedule.ApiErrorText(answer) {
			// Hash the pair, not a NUL-delimited string that JSONB cannot store.
			out.Answers[key] = evidenceHash(answer)
		}
		if calls := scheduleCalls(items); len(calls) > 0 {
			if out.Seen == nil {
				out.Seen, out.Calls = map[string][]schedule.ScheduleToolCall{}, map[string][]string{}
			}
			out.Seen[key], out.Calls[key] = calls, schedule.ScheduleCallKeys(calls)
		}
	}
	return out, true
}

// raiseScheduledTodo raises task's linked to-do after run's no-progress result: its supervisor hears the check's
// signal once, and a second no-progress run that waited long enough asks the owner to decide (task_review). It is
// task's progress with what it marked (signaled, escalated); false when the to-do is no longer open.
func (s *Service) raiseScheduledTodo(ctx context.Context, task schedule.Task, run schedule.ScheduleRun, result schedule.ScheduleTodoAssessment) (schedule.ScheduleTodoProgress, bool) {
	t, ok := s.todoNow(task.TodoID)
	t = s.withBrief(t)
	if !ok || !scheduledTodoOpen(t) {
		return schedule.ScheduleTodoProgress{}, false
	}
	progress := *task.TodoProgress
	if result.NoProgress >= 2 && progress.EscalationRun == "" {
		progress.EscalationRun = run.ID // replay a completed assessment from an older hub
	}
	lang := s.lang(ctx)
	detail := i18n.T(lang, "assistant-schedule.todo_stalled", i18n.Args{
		"name": task.LabelIn(lang), "count": result.NoProgress, "reason": result.Reason,
	})
	// How long nothing new came: from the streak's baseline to this run's own read of the evidence. A run sent while
	// the one before it was still being read (each in a new chat) starts before that baseline was read.
	quiet := progress.Quiet(run.At)
	if !progress.Signaled {
		// The hub's check, about the task's Agent: its computer and session, not those of the conversation the run
		// went to, and never worded as the Agent's own report (#11587).
		g := superviseSignal{Todo: t.ID, Kind: sigCheck, Report: checkNoProgressReport, Key: run.ID, At: run.At,
			Detail: detail + "\n" + run.ID, Minutes: int(quiet.Minutes())}
		if ag := scheduleAgent(t); ag.SessionID != "" {
			g.Machine, g.Session = ag.MachineID, ag.SessionID
		}
		s.signal(g)
		progress.Signaled = true
	}
	// A committed review is the outcome; its marker may still need saving after a partial write or restart.
	if result.NoProgress >= 2 && !progress.Escalated && t.Supervision.State == reviewNeedsUser {
		if n := len(t.Supervision.Reviews); n > 0 {
			review := t.Supervision.Reviews[n-1]
			progress.Escalated = review.Verdict == reviewNeedsUser && strings.HasSuffix(review.Note, "\n"+progress.EscalationRun)
		}
	}
	// Never overwrite another question already waiting for the owner, and ask only once the task went without progress
	// for as long as the no_progress signal waits (scheduleAskAfter): two short windows are no reason on a long task.
	due := quiet > 0 && quiet >= s.scheduleAskAfter(t) && !autonomy.StallStaysWithSupervisor(s.settings(ctx).OrchestrationPolicy, task.StallPolicy, progress.Snapshot.Waiting)
	if result.NoProgress >= 2 && due && !progress.Escalated && t.Supervision.State != reviewNeedsUser {
		change := i18n.T(lang, "assistant-schedule.todo_change")
		wait := i18n.T(lang, "assistant-schedule.todo_wait")
		args, _ := json.Marshal(map[string]any{
			"todo_id": t.ID, "verdict": reviewNeedsUser, "why_owner": whyPriority,
			"note":           detail + "\n" + progress.EscalationRun,
			"reason":         i18n.T(lang, "assistant-schedule.todo_decide", i18n.Args{"reason": result.Reason}),
			"prior_decision": i18n.T(lang, "assistant-decision_brief.none_recorded"),
			"new_context":    detail,
			"recommend":      change, "cost_of_waiting": i18n.T(lang, "assistant-schedule.todo_wait_cost"),
			"options": []DecisionOption{
				{Label: change, LeadsTo: i18n.T(lang, "assistant-schedule.todo_change_result")},
				{Label: wait, LeadsTo: i18n.T(lang, "assistant-schedule.todo_wait_result")},
			},
			// Revisit the decision, never silently change the owner's approved strategy.
			"deadline": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339), "reversible": false,
		})
		supervisor := t.Supervision.Supervisor
		if s.agentSupervised(t) {
			// A worker's Agent reference is not a conversation; use the authority above its leader.
			supervisor, _ = s.supervisorAboveTask(ctx, t)
		} else if supervisor == "" {
			supervisor = t.Origin
		}
		// Marked as the check's: the owner's answer goes to the supervisor, not the Agent at work (checkDecided). A new
		// no-progress streak is a new round, so its decision is raised even when it reads like the last one.
		if _, err := s.toolTaskReview(withScheduledCheck(ctx, task.ID, progress.EscalationRun), supervisor, args); err != nil {
			s.logf("task %s: no-progress decision: %v", task.ID, err)
		} else {
			progress.Escalated = true
		}
	}
	return progress, true
}

// signalScheduledTodoSaveFailed tells task's linked to-do's supervision that run's progress could not be saved
// (detail says why).
func (s *Service) signalScheduledTodoSaveFailed(task schedule.Task, run schedule.ScheduleRun, detail string) {
	// A failed write must reach supervision; a committed assessment keeps its evidence and count. It is the hub's
	// check that failed, about the task's Agent, not the conversation the run went to (#11587).
	g := superviseSignal{Todo: task.TodoID, Kind: sigCheck, Report: checkErrorReport,
		Key: run.ID + ":progress_error", At: run.At, Detail: detail + "\n" + run.ID}
	if t, ok := s.todoNow(task.TodoID); ok {
		if ag := scheduleAgent(t); ag.SessionID != "" {
			g.Machine, g.Session = ag.MachineID, ag.SessionID
		}
	}
	s.signal(g)
}

// scheduleAskAfter is how long a linked to-do may go without progress before its check asks the owner: the floor the
// no_progress signal uses (supervisepure.SpinAfter: at least 30 minutes, or 1.5× what the task should take), so a long task is not
// raised to the owner after two short windows. Its supervisor hears of the first no-progress run either way.
func (s *Service) scheduleAskAfter(t Todo) time.Duration {
	if s.todoAskAfter > 0 {
		return s.todoAskAfter
	}
	expect := 0
	if t.Supervision != nil {
		expect = t.Supervision.ExpectMinutes
	}
	return supervisepure.SpinAfter(expect)
}

// The check a decision came from. escalateScheduledTodo raises its decision through task_review, whose conclusion
// keeps the schedule's ID on the ask (acceptAsk.Check), so the owner's answer goes to the supervisor (checkDecided).
type scheduledCheckKey struct{}

func withScheduledCheck(ctx context.Context, schedule, streak string) context.Context {
	return context.WithValue(decisionbrief.WithRound(ctx, streak), scheduledCheckKey{}, schedule)
}

func scheduledCheckOf(ctx context.Context) string {
	id, _ := ctx.Value(scheduledCheckKey{}).(string)
	return id
}

// checkDecided hands the owner's option label on decision a, which task t's recurring progress check raised (a.Check),
// to t's supervising conversation, not its Agent. Change approach asks the supervisor for another approach and Keep
// waiting keeps the one it has: neither is an instruction for the Agent at work, which hears only what the supervisor
// then sends it. The supervisor gets the decision as asked, with each option's result. A worker's decision goes to
// the conversation above its task leader, which reviewed it. told: the answer is already in the Agent's chat (the
// owner named the option there, or a conversation passed it on: decisionTold), and the supervisor hears that instead of
// "not told". The caller records the decision and ends the ask.
func (s *Service) checkDecided(ctx context.Context, t Todo, a *acceptAsk, label string, told bool) error {
	if a.Check == parkDelayCheck {
		return s.decideParkDelay(ctx, t, a, label, told)
	}
	if err := s.userDecided(ctx, t.ID, a.AskedAt); err != nil {
		return err
	}
	g := superviseSignal{Todo: t.ID, Kind: sigCheck, Report: checkDecidedReport,
		Key: checkDecidedReport + "@" + a.AskedAt.UTC().Format(time.RFC3339Nano), Detail: label,
		Decision: s.signalDecision(ctx, a), Told: told}
	if ag := scheduleAgent(t); ag.SessionID != "" {
		g.Machine, g.Session = ag.MachineID, ag.SessionID
	}
	if s.agentSupervised(t) {
		g.To, _ = s.supervisorAboveTask(ctx, t)
	}
	s.signal(g)
	return nil
}

// scheduleAgent is the task Agent a check's signal names: the latest one still working on t, else the latest one.
func scheduleAgent(t Todo) TodoAgent {
	for i := len(t.Agents) - 1; i >= 0; i-- {
		if a := t.Agents[i]; a.ReleasedAt == nil && a.DismissedAt == nil {
			return a
		}
	}
	return lastAgent(t)
}
