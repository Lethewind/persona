package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"slices"
	"time"
)

// The completion check on a task (#3180, docs/assistant/todos.md "Automatic completion"): every automatic judgment of a
// task's work (autoFinishTask, done.go) is kept on the todo as its check, the verdict with its reason in the user's
// language, so an open task whose agents stopped can say why it is not done ("Stopped, not done yet · waiting for CI").
// It is kept with the task's stage and delivery (reportStagesKey: no migration), and only while the judgment is still
// current. A new turn of one of its agents (taskWorking) or a reopen (setTodoRow) clears it: it judged earlier work.

// TodoCheck is the hub's latest automatic completion judgment of a task (Todo.Check): Verdict one of done, not_done,
// waiting, needs_user, undelivered, unsure; Reason the judge's one line ("" when it gave none); At when it was judged;
// WorkSince the start of the stretch of work it judged.
type TodoCheck struct {
	Verdict              string                              `json:"verdict"`
	Reason               string                              `json:"reason,omitempty"`
	At                   time.Time                           `json:"at"`
	WorkSince            time.Time                           `json:"work_since"`
	DeliveryVerification *assistantwire.DeliveryVerification `json:"delivery_verification,omitempty"`
}

// Reasons the hub gives itself when it decides without the model (taskDoneWithoutModel), by i18n key: what is kept
// on the check is in the user's language, while the judgment's own Reason stays as the supervisor reads it.
const (
	checkReasonAgyUnlinked = "assistant-tasks.check_agy_unlinked"
	checkReasonNoReply     = "assistant-tasks.check_no_reply"
	checkReasonSideTurn    = "assistant-tasks.check_side_turn"
	checkReasonInterrupted = "assistant-tasks.interrupted"
	doneReasonFallback     = "assistant-tasks.done" // a done verdict with no reason
)

func checkOf(l i18n.Lang, c taskDoneCheck, work, at time.Time) TodoCheck {
	reason := c.Reason
	if c.reasonKey != "" {
		reason = i18n.T(l, c.reasonKey)
	} else if reason == "" && c.Verdict == verdictDone {
		reason = i18n.T(l, doneReasonFallback)
	}
	return TodoCheck{Verdict: c.Verdict, Reason: reason, At: at, WorkSince: work, DeliveryVerification: c.DeliveryVerification}
}

func doneReportOf(v *Supervision, since time.Time) (string, string) {
	if v == nil || v.Progress == nil {
		return "", ""
	}
	var lastReview time.Time
	if n := len(v.Reviews); n > 0 {
		lastReview = v.Reviews[n-1].At
	}
	return deliveryverify.DoneReportContext(v.Progress.Kind == upReportDone, v.Progress.Text, v.Progress.Detail, v.Progress.Evidence, v.Progress.At, since, lastReview)
}

func verifyDeliveryForTodo(ctx context.Context, s *Service, t Todo, primary string, current, previous []string) *assistantwire.DeliveryVerification {
	linked, err := s.todoDeliveryPRs(ctx, t)
	primary, prs := deliveryverify.ResolveTargetPRs(primary, t.PRURL, t.PRs, linked, err)
	if !deliveryverify.HasTargetSources(primary, prs, current, previous) {
		return nil
	}
	return deliveryverify.CheckSourcesPtr(ctx, s.call, s.codeHostFor, primary, prs, current, previous, s.taskAgents(ctx, t), time.Now().UTC())
}

func verifyTaskDoneDelivery(ctx context.Context, s *Service, t Todo, c taskDoneCheck, since time.Time) *assistantwire.DeliveryVerification {
	current := slices.Clone(c.claimCurrent)
	if extra, _ := doneReportOf(t.Supervision, since); extra != "" {
		current = append([]string{extra}, current...)
	}
	return verifyDeliveryForTodo(ctx, s, t, "", current, c.claimEarlier)
}

func collectReplyClaims(replies []taskDoneReply) (current, previous []string) {
	for _, r := range replies {
		if r.claimCurrent != "" {
			current = append(current, r.claimCurrent)
		}
		if r.claimEarlier != "" {
			previous = append(previous, r.claimEarlier)
		}
	}
	return current, previous
}

func todoDeliveryVerification(t Todo) *assistantwire.DeliveryVerification {
	if t.Check == nil {
		return nil
	}
	return t.Check.DeliveryVerification
}

// ensureDeliveryEvidence returns t's cached evidence for binding, or computes and keeps a fresh report for the current round.
func ensureDeliveryEvidence(ctx context.Context, s *Service, t Todo, binding, extraCurrent, primary string) *assistantwire.DeliveryVerification {
	if s != nil && t.ID != "" {
		if cur, ok := s.todoNow(t.ID); ok {
			t = cur
		}
	}
	if t.Check != nil && deliveryverify.FreshForAuth(t.Check.DeliveryVerification, binding, func() bool { return s != nil && s.githubAuthReady(ctx) }) {
		return t.Check.DeliveryVerification
	}
	replies, _, _ := s.taskReplies(ctx, t)
	current, previous := collectReplyClaims(replies)
	if extraCurrent != "" {
		current = append([]string{extraCurrent}, current...)
	} else if extra, _ := doneReportOf(t.Supervision, time.Time{}); extra != "" {
		current = append([]string{extra}, current...)
	}
	report := deliveryverify.Bind(verifyDeliveryForTodo(ctx, s, t, primary, current, previous), binding)
	if report != nil && s != nil && t.ID != "" {
		if cur, ok := s.todoNow(t.ID); ok && cur.DoneAt == nil && cur.Supervision != nil {
			_, reportBind := doneReportOf(cur.Supervision, time.Time{})
			if deliveryverify.BindingCurrent(binding, reviewKey(cur.Supervision), reportBind) {
				saveDeliveryEvidence(ctx, s, t.ID, report)
			}
		}
	}
	return report
}

// reviewDeliveryEvidence returns t's cached round evidence, computing and keeping a fresh report only when keep is true.
func reviewDeliveryEvidence(ctx context.Context, s *Service, t Todo, keep bool) *assistantwire.DeliveryVerification {
	if cur, ok := s.todoNow(t.ID); ok {
		t = cur
	}
	if t.Supervision == nil {
		return nil
	}
	var existing *assistantwire.DeliveryVerification
	if t.Check != nil {
		existing = t.Check.DeliveryVerification
	}
	extra, reportBind := doneReportOf(t.Supervision, time.Time{})
	cached, binding := deliveryverify.SelectReviewBindingForAuth(existing, reviewKey(t.Supervision), reportBind, t.Supervision.State == reviewPending, func() bool { return s != nil && s.githubAuthReady(ctx) })
	if cached != nil || !keep {
		return cached
	}
	return ensureDeliveryEvidence(ctx, s, t, binding, extra, "")
}

func clearCheckEvidence(c *TodoCheck) *TodoCheck {
	if c == nil || c.DeliveryVerification == nil {
		return c
	}
	if c.Verdict == "" && c.Reason == "" {
		return nil
	}
	cp := *c
	cp.DeliveryVerification = nil
	return &cp
}

func bindDeliveryEvidence(ctx context.Context, s *Service, id string, report *assistantwire.DeliveryVerification, key string) {
	if report != nil {
		saveDeliveryEvidence(ctx, s, id, deliveryverify.Bind(report, deliveryverify.ReviewBinding(key)))
	}
}

func saveDeliveryEvidence(ctx context.Context, s *Service, id string, report *assistantwire.DeliveryVerification) {
	if s == nil || id == "" || report == nil {
		return
	}
	updateTaskCheck(ctx, s, id, func(cur *TodoCheck) (*TodoCheck, bool) {
		next := TodoCheck{At: report.CheckedAt}
		if cur != nil {
			next = *cur
		}
		next.DeliveryVerification = report
		return &next, true
	})
}

func keepTaskCheckLocked(ctx context.Context, s *Service, t Todo, work time.Time, c taskDoneCheck) {
	if !s.taskWorkCurrent(t.ID, work) {
		return
	}
	check := checkOf(s.lang(ctx), c, work, time.Now().UTC())
	if s.storeTaskCheck(ctx, t.ID, &check) {
		s.todosChanged(ctx)
	}
}

func (s *Service) keepTaskCheck(ctx context.Context, t Todo, work time.Time, c taskDoneCheck) {
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	keepTaskCheckLocked(ctx, s, t, work, c)
}

func (s *Service) clearTaskCheck(ctx context.Context, id string) {
	if s.storeTaskCheck(ctx, id, nil) {
		s.todosChanged(ctx)
	}
}

func (s *Service) storeTaskCheck(ctx context.Context, id string, check *TodoCheck) bool {
	return updateTaskCheck(ctx, s, id, func(cur *TodoCheck) (*TodoCheck, bool) { return check, check != nil || cur != nil })
}

func updateTaskCheck(ctx context.Context, s *Service, id string, fn func(*TodoCheck) (*TodoCheck, bool)) bool {
	b := &s.reports
	b.mu.Lock()
	if !s.loadStagesLocked(ctx) {
		b.mu.Unlock()
		s.logf("task %s: check not kept: the stages could not be read", id)
		return false
	}
	cur := b.stages[id]
	next, ok := fn(cur.Check)
	if !ok {
		b.mu.Unlock()
		return false
	}
	cur.Check = next
	if cur.empty() {
		delete(b.stages, id)
	} else {
		b.stages[id] = cur
	}
	if err := s.putStages(ctx, b.stages); err != nil {
		s.logf("task %s: check: %v", id, err)
	}
	b.mu.Unlock()
	s.todos.mu.Lock()
	if t := s.todos.todos[id]; t != nil {
		t.Check = next
	}
	s.todos.mu.Unlock()
	return true
}

func (s *Service) dropReopenedCheck(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.storeTaskCheck(ctx, id, nil)
}
