package schedule

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ScheduleTodoAssessment describes observable evidence, not acceptance of the work.
type ScheduleTodoAssessment struct {
	TodoID string `json:"todo_id"`
	// pending, baseline, progress, working, no_progress, unknown, error, inactive, not_run, superseded
	State      string `json:"state"`
	NoProgress int    `json:"no_progress,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

type ScheduleTodoSnapshot struct {
	Answers       map[string]string `json:"answers,omitempty"`
	Criteria      map[string]string `json:"criteria,omitempty"`
	Report        string            `json:"report,omitempty"`
	Unknown       bool              `json:"unknown,omitempty"`
	GlobalUnknown bool              `json:"global_unknown,omitempty"`
	Unreadable    map[string]bool   `json:"unreadable,omitempty"` // Agent identities whose evidence could not be read
	// Calls: each Agent's distinct tool calls in its latest turn, hashed (scheduleCallKeys); At: when it was read. The
	// next check tells new work from waits and repeats by them (scheduledTodoWork).
	Calls map[string][]string `json:"calls,omitempty"`
	At    time.Time           `json:"at,omitzero"`
	// Waiting: the to-do's waiting_kind when it was read; a keep_waiting schedule holds its owner ask only on
	// "external" (stallKeepsWaiting).
	Waiting string                        `json:"waiting,omitempty"`
	Seen    map[string][]ScheduleToolCall `json:"-"` // the latest turns' calls as read, for comparing; not kept
}

func (v ScheduleTodoSnapshot) validate() error {
	// Check decoded strings: literal backslash-u0000 text is valid JSONB.
	for _, entries := range []map[string]string{v.Answers, v.Criteria} {
		for key, value := range entries {
			if strings.ContainsRune(key, 0) || strings.ContainsRune(value, 0) {
				return errors.New("progress snapshot contains NUL")
			}
		}
	}
	if strings.ContainsRune(v.Report, 0) {
		return errors.New("progress snapshot contains NUL")
	}
	for key := range v.Unreadable {
		if strings.ContainsRune(key, 0) {
			return errors.New("progress snapshot contains NUL")
		}
	}
	return nil
}

// Kept with the schedule, not just the capped, shared run history.
type ScheduleTodoProgress struct {
	Run        string                 `json:"run"`
	At         time.Time              `json:"at"`
	Snapshot   ScheduleTodoSnapshot   `json:"snapshot"`
	Assessment ScheduleTodoAssessment `json:"assessment"`
	NoProgress int                    `json:"no_progress"`
	// Since: when the evidence the streak's first no-progress run compared with was read; Calls: the tool calls its
	// runs saw, all waits or repeats. Zero without a streak.
	Since     time.Time `json:"since,omitzero"`
	Calls     int       `json:"calls,omitempty"`
	Signaled  bool      `json:"signaled,omitempty"`
	Escalated bool      `json:"escalated,omitempty"`
	// Kept before creating the review, so a failed final marker write can recognize its own decision.
	EscalationRun string `json:"escalation_run,omitempty"`
}

// todoLink is a tool call's todo_id and stall_policy: nil leaves each as it is.
type todoLink struct {
	id, stallPolicy *string
}

// The stall policies a linked schedule takes (stall_policy). "" (or "ask" from a tool) is the default: a long
// no-progress streak asks the owner Change approach / Keep waiting (the host's RaiseScheduledTodo).
const (
	StallPolicyAsk         = "ask"
	StallPolicyKeepWaiting = "keep_waiting"
)

// StallKeepWaitingMax bounds a keep_waiting hold: a to-do quiet this long is raised as if it had no policy, so a
// wait that never ends still reaches the owner.
const StallKeepWaitingMax = 72 * time.Hour

var errStallPolicyNeedsTodo = errors.New("stall_policy needs a todo_id on a recurring schedule")

func checkStallPolicy(p string) error {
	if p != "" && p != StallPolicyKeepWaiting {
		return fmt.Errorf("stall_policy %q: use \"ask\" (default: a long stall asks the owner) or \"keep_waiting\" (hold that ask while the to-do waits on something external)", p)
	}
	return nil
}

// todoLinkArg checks a tool call's todo_id and stall_policy; "ask" is stored as "".
func todoLinkArg(id, policy *string) (todoLink, error) {
	link := todoLink{id: id}
	if policy != nil {
		p := strings.TrimSpace(*policy)
		if p == StallPolicyAsk {
			p = ""
		}
		if err := checkStallPolicy(p); err != nil {
			return todoLink{}, err
		}
		link.stallPolicy = &p
	}
	return link, nil
}

func bindScheduleTodo(t *Task, link todoLink) error {
	if id := link.id; id != nil {
		value := strings.TrimSpace(*id)
		if t.TodoID != value {
			// A policy was given for the wait of the to-do it named, not for another one.
			t.TodoID, t.TodoProgress, t.StallPolicy = value, nil, ""
		}
	}
	if link.stallPolicy != nil {
		t.StallPolicy = *link.stallPolicy
	}
	if t.StallPolicy != "" && (t.TodoID == "" || t.Repeat == RepeatOnce) {
		return errStallPolicyNeedsTodo
	}
	return nil
}

// Quiet is how long the streak of p has gone without progress as of its latest read: from the evidence its baseline
// compared with to the read itself (or run, the run's time, for a snapshot without one). Zero without a streak.
func (p ScheduleTodoProgress) Quiet(run time.Time) time.Duration {
	if seen := cmp.Or(p.Snapshot.At, run); !p.Since.IsZero() && seen.After(p.Since) {
		return seen.Sub(p.Since)
	}
	return 0
}

// stallKeepsWaiting says whether a no-progress streak is held from the supervisor's signal and the owner's question:
// only under keep_waiting, only while the linked to-do waits on something external (a quota queue, stock, a remote
// build or release), and only for StallKeepWaitingMax. A to-do waiting on the owner (owner_decision, owner_action) or on
// nothing, a failed run (not_run) and a cancelled or unlinked schedule follow the default.
func stallKeepsWaiting(policy, waiting string, quiet time.Duration) bool {
	return policy == StallPolicyKeepWaiting && waiting == db.WaitingKindExternal && quiet < StallKeepWaitingMax
}

func ScheduledTodoAdvanced(before, after ScheduleTodoSnapshot) bool {
	globalUnknown := before.GlobalUnknown || (before.Unknown && len(before.Unreadable) == 0)
	for agent, answer := range after.Answers {
		old, known := before.Answers[agent]
		if answer != "" && old != answer && (known || !globalUnknown && !before.Unreadable[agent]) {
			return true
		}
	}
	for criterion, state := range after.Criteria {
		if old, ok := before.Criteria[criterion]; ok && old != state {
			return true
		}
	}
	return after.Report != "" && after.Report != before.Report && (before.Report != "" || !globalUnknown)
}

func RetainTodoEvidence(before, after ScheduleTodoSnapshot) ScheduleTodoSnapshot {
	out := after
	// A failed read must not replace a previously readable baseline with an unknown one.
	out.Unknown = before.Unknown && after.Unknown
	out.GlobalUnknown = before.GlobalUnknown && after.GlobalUnknown
	if after.Unknown && len(after.Criteria) == 0 {
		out.Criteria = maps.Clone(before.Criteria)
	}
	out.Answers = maps.Clone(before.Answers)
	if out.Answers == nil {
		out.Answers = map[string]string{}
	}
	maps.Copy(out.Answers, after.Answers)
	if out.Report == "" {
		out.Report = before.Report
	}
	// An Agent whose turn could not be read keeps the calls it had, so its next repeat is still one.
	out.Calls = maps.Clone(before.Calls)
	if out.Calls == nil && len(after.Calls) > 0 {
		out.Calls = map[string][]string{}
	}
	maps.Copy(out.Calls, after.Calls)
	return out
}

// scheduleCallsKept bounds the distinct calls a snapshot keeps for one Agent. A call older than these, seen again, is
// only a repeat when its time says it came before the last check.
const scheduleCallsKept = 64

// ScheduleToolCall is one tool call of an Agent's latest turn as a check reads it.
type ScheduleToolCall struct {
	at   time.Time
	key  string // its name and input, hashed: the same command again has the same key
	wait bool   // it waits, polls or checks CI (activityCall)
}

// NewScheduleToolCall is a call made at at, named key (scheduleCallKey); wait: it waits, polls or checks CI.
func NewScheduleToolCall(at time.Time, key string, wait bool) ScheduleToolCall {
	return ScheduleToolCall{at: at, key: key, wait: wait}
}

// ScheduleCallKeys are the distinct keys of calls, the latest last, at most scheduleCallsKept; nil for none.
func ScheduleCallKeys(calls []ScheduleToolCall) []string {
	var out []string
	seen := map[string]bool{}
	for i := len(calls) - 1; i >= 0 && len(out) < scheduleCallsKept; i-- {
		if k := calls[i].key; !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	slices.Reverse(out)
	return out
}

// scheduleWork is the tool work a check saw since its baseline: the calls made since (each one), how many of them were
// work (not a wait, not a repeat), and when the latest one came.
type scheduleWork struct {
	calls, work int
	latest      time.Time
}

// scheduledTodoWork is the tool work in after (its Agents' latest turns as read) since the baseline before was read at
// since. A call without a time, or from before since, belongs to the baseline: it is no new call, and a call like it
// later is a repeat. Without since nothing can be told apart, and nothing counts.
func scheduledTodoWork(before, after ScheduleTodoSnapshot, since time.Time) scheduleWork {
	var w scheduleWork
	if since.IsZero() {
		return w
	}
	for agent, calls := range after.Seen {
		old := map[string]bool{}
		for _, k := range before.Calls[agent] {
			old[k] = true
		}
		for _, c := range calls {
			if c.at.IsZero() || !c.at.After(since) {
				old[c.key] = true
				continue
			}
			w.calls++
			if c.at.After(w.latest) {
				w.latest = c.at
			}
			if !c.wait && !old[c.key] {
				w.work++
			}
			old[c.key] = true
		}
	}
	return w
}

// scheduleSince is when the evidence of baseline was read: its own time, or (written before snapshots kept one) the
// time of the run that left it.
func scheduleSince(baseline ScheduleTodoSnapshot, run time.Time) time.Time {
	if !baseline.At.IsZero() {
		return baseline.At
	}
	return run
}

// scheduleWorkingReason is the reason of an assessment that found tool work and no visible progress.
func scheduleWorkingReason(l i18n.Lang, loc *time.Location, since, now time.Time, w scheduleWork) string {
	return i18n.T(l, "assistant-schedule.todo_working", i18n.Args{"count": w.calls,
		"since": scheduleClock(loc, since, now), "at": scheduleClock(loc, w.latest, now)})
}

// ScheduleEvidence is a no-progress assessment's reason: since when nothing new was seen, and whether its Agents made
// no tool calls at all or only calls that waited or repeated. The owner's decision and the supervisor's signal
// say the same, so neither quotes a run's summary (often "the work goes on fine") as the reason there is no progress.
func ScheduleEvidence(l i18n.Lang, loc *time.Location, since, now time.Time, calls int) string {
	args := i18n.Args{"since": scheduleClock(loc, since, now)}
	if calls == 0 {
		return i18n.T(l, "assistant-schedule.todo_evidence_quiet", args)
	}
	args["count"] = calls
	return i18n.T(l, "assistant-schedule.todo_evidence_waiting", args)
}

// scheduleClock is t on the owner's clock: the time alone on now's day, with its date on another.
func scheduleClock(loc *time.Location, t, now time.Time) string {
	t, now = t.In(loc), now.In(loc)
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("01-02 15:04")
}

// scheduledRunReply is a linked run's own reply, its assessment's explanation (and so the reason of the owner decision a
// second no-progress run raises, escalateScheduledTodo); "" when it cannot be told apart, and the assessment then says
// what the hub saw (todo_no_evidence). The reply is the one to the run's own prompt (runReply). A run in its source
// conversation shares that conversation with its other work: its supervision messages, the owner's words, the runs of
// other schedules sent there. Two linked runs due in the same minute are answered one after the other, and both
// watchers see the conversation settle after the second answer, so that conversation's latest turn put one run's
// reply on the other's to-do (#11553). Only a run in a conversation of its own, where nothing else goes and a run is
// skipped rather than stacked on the last one, still falls back to the latest turn when its prompt is not on the page.
func (s *Component) scheduledRunReply(ctx context.Context, task Task, run ScheduleRun) string {
	items, ok := s.taskStateItems(ctx, run.MachineID, run.SessionID)
	if !ok {
		return ""
	}
	if reply, found := runReply(items, task.StateRunKey); found || run.Conversation == "source" {
		return reply
	}
	_, last := splitLastTurn(items)
	_, reply := turnExchange(last)
	return reply
}

// runReply is the reply in items to the prompt the hub sent for the run whose key is key (runKeyIn): the last reply
// after that prompt, up to the next message that opened a turn of its own. found says whether that prompt is in items;
// with it, reply is "" when nothing answered it, or when its turn was not its own: the prompt was queued into another
// turn, or another message was queued into its turn, and a reply after that answers both.
func runReply(items []proto.Item, key string) (reply string, found bool) {
	if key == "" {
		return "", false
	}
	i := len(items) - 1
	for i >= 0 && runKeyIn(items[i]) != key {
		i--
	}
	if i < 0 {
		return "", false
	}
	if items[i].Queued {
		return "", true
	}
	for _, it := range items[i+1:] {
		if it.Kind != proto.KindText || strings.TrimSpace(it.Text) == "" {
			continue
		}
		switch it.Role {
		case "user":
			if it.Queued {
				return "", true
			}
			return reply, true
		case "assistant":
			reply = strings.TrimSpace(it.Text)
		}
	}
	return reply, true
}

func (s *Component) FinishScheduledTodo(ctx context.Context, task Task, run ScheduleRun) {
	if task.TodoID == "" || task.Repeat == RepeatOnce || run.ID == "" {
		return
	}
	var after ScheduleTodoSnapshot
	var active bool
	if run.Status != RunFailed {
		after, active = s.host.ScheduledTodoSnapshot(ctx, task, run)
	}
	reason := run.Error
	if reason == "" {
		reason = s.scheduledRunReply(ctx, task, run)
	}
	reason = textfmt.Clip(textfmt.OneLine(strings.ReplaceAll(reason, "\x00", "")), 500)
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		return
	}
	i := sc.IndexLocked(task.ID)
	j := slices.IndexFunc(sc.Runs, func(r ScheduleRun) bool { return r.ID == run.ID })
	if i < 0 || sc.Tasks[i].TodoID != task.TodoID || sc.Tasks[i].Repeat == RepeatOnce {
		sc.Mu.Unlock()
		return
	}
	evicted := j < 0
	if evicted {
		// The watcher still owns the original identity even after unrelated runs evicted its row.
		sc.Runs = append(sc.Runs, run)
		sc.Runs = trimRuns(sc.Runs, sc.Tasks)
		j = len(sc.Runs) - 1
	}
	cur := sc.Tasks[i]
	failed := run.Status == RunFailed || sc.Runs[j].Status == RunFailed
	if failed {
		sc.Runs[j].Status = RunFailed
		sc.Runs[j].TodoProgress = &ScheduleTodoAssessment{TodoID: task.TodoID, State: "not_run", Reason: reason}
	} else if old := cur.TodoProgress; old != nil && old.Run == run.ID && old.Assessment.State != "" {
		// Recover a history write that failed after the schedule's assessment was durable.
		result := old.Assessment
		sc.Runs[j].TodoProgress = &result
	}
	if sc.Runs[j].TodoProgress == nil || sc.Runs[j].TodoProgress.State == "pending" || sc.Runs[j].TodoProgress.State == "error" {
		result := ScheduleTodoAssessment{TodoID: task.TodoID, State: "no_progress", Reason: reason}
		progress := ScheduleTodoProgress{Run: run.ID, At: run.At, Snapshot: after}
		before := task.TodoBefore
		// The first run since the link only sets the baseline: compared with what was there just before it was sent,
		// it would judge only its own few seconds, and an Agent at work rarely writes in those (#11587).
		first := cur.TodoProgress == nil
		var since time.Time // when the baseline's evidence was read: tool calls after it are new
		if old := cur.TodoProgress; old != nil {
			oldIndex := slices.IndexFunc(sc.Runs, func(r ScheduleRun) bool { return r.ID == old.Run })
			if old.At.After(run.At) || old.Run != run.ID && old.At.Equal(run.At) &&
				(evicted || oldIndex < 0 || j < oldIndex) {
				result.State = "superseded"
			} else {
				progress.NoProgress, progress.Signaled, progress.Escalated = old.NoProgress, old.Signaled, old.Escalated
				progress.Since, progress.Calls = old.Since, old.Calls
				since = scheduleSince(old.Snapshot, old.At)
				progress.EscalationRun = old.EscalationRun
				if progress.EscalationRun == "" && old.NoProgress >= 2 {
					progress.EscalationRun = old.Run // recover a partial write made before this field existed
				}
				baseline := old.Snapshot
				legacyUnknown := old.Assessment.State == "unknown" && len(baseline.Unreadable) == 0
				if before != nil && (len(baseline.Unreadable) > 0 || legacyUnknown) {
					// Known evidence keeps its older baseline. A first readable answer is only a baseline
					// when it was already present before dispatch, not proof that this run advanced it.
					baseline.Answers = maps.Clone(old.Snapshot.Answers)
					if baseline.Answers == nil {
						baseline.Answers = map[string]string{}
					}
					for agent, answer := range before.Answers {
						if baseline.Answers[agent] == "" && (baseline.Unreadable[agent] || legacyUnknown) {
							baseline.Answers[agent] = answer
						}
					}
				}
				before = &baseline
			}
		}
		lang, loc := s.lang(ctx), s.location(ctx)
		var work scheduleWork
		if !first && before != nil {
			work = scheduledTodoWork(*before, after, since)
		}
		restart := func() { // progress, or nothing to judge: the streak starts over
			progress.NoProgress, progress.Signaled, progress.Escalated = 0, false, false
			progress.EscalationRun, progress.Since, progress.Calls = "", time.Time{}, 0
		}
		switch {
		case result.State == "superseded":
		case !active || !cur.Enabled:
			result.State = "inactive"
			restart()
		case first:
			result.State, result.Reason = "baseline", i18n.T(lang, "assistant-schedule.todo_baseline")
			restart()
		case before == nil:
			result.State = "unknown"
		case ScheduledTodoAdvanced(*before, after):
			result.State = "progress"
			restart()
		case work.work > 0:
			// Tool calls that are neither waits nor repeats: the Agent works, though it has not written yet.
			result.State, result.Reason = "working", scheduleWorkingReason(lang, loc, since, run.At, work)
			restart()
		case before.Unknown || after.Unknown || task.TodoBefore != nil && task.TodoBefore.Unknown:
			result.State = "unknown"
		default:
			if progress.NoProgress == 0 || progress.Since.IsZero() {
				progress.Since = cmp.Or(since, run.At)
			}
			if progress.NoProgress == 0 {
				progress.Calls = 0
			}
			progress.NoProgress++
			progress.Calls += work.calls
			// What was seen, not the run's own summary, which often says the work goes on fine.
			result.Reason = ScheduleEvidence(lang, loc, progress.Since, run.At, progress.Calls)
		}
		if result.State == "no_progress" && progress.NoProgress >= 2 && progress.EscalationRun == "" {
			progress.EscalationRun = run.ID
		}
		if before != nil {
			progress.Snapshot = RetainTodoEvidence(*before, after)
		}
		result.NoProgress = progress.NoProgress
		if result.Reason == "" {
			result.Reason = i18n.T(s.lang(ctx), "assistant-schedule.todo_no_evidence")
		}
		if result.State == "unknown" {
			result.Reason = i18n.T(s.lang(ctx), "assistant-schedule.todo_unknown", i18n.Args{"reason": result.Reason})
		}
		progress.Assessment = result
		tasks := slices.Clone(sc.Tasks)
		if result.State != "superseded" {
			tasks[i].TodoProgress = &progress
		}
		if err = progress.Snapshot.validate(); err == nil {
			err = s.SaveLocked(sc, tasks)
		}
		if err != nil {
			sc.Mu.Unlock()
			s.scheduledTodoSaveFailed(ctx, task, run, err, nil)
			return
		}
		sc.Runs[j].TodoProgress = &result
	}
	result := *sc.Runs[j].TodoProgress
	if s.store() != nil {
		err = s.saveSingleRunUpsertLocked(ctx, sc, sc.Runs[j], func(r ScheduleRun) bool { return r.ID == run.ID }, func(r *ScheduleRun) {
			if failed {
				r.Status = RunFailed
			}
			cp := result
			r.TodoProgress = &cp
		})
	}
	cur = sc.Tasks[i]
	sc.Mu.Unlock()
	if err != nil {
		s.scheduledTodoSaveFailed(ctx, task, run, err, &result)
		// The task's assessment is durable even if its history write failed.
	}
	s.BroadcastSchedule()
	if result.State != "no_progress" || !cur.Enabled || cur.TodoProgress == nil || cur.TodoProgress.Run != run.ID {
		return
	}
	if p := cur.TodoProgress; stallKeepsWaiting(cur.StallPolicy, p.Snapshot.Waiting, p.Quiet(run.At)) {
		// Nothing marked signaled or escalated: the first run past the hold, or after the wait ends, raises it.
		return
	}
	s.EscalateScheduledTodo(ctx, cur, run, result)
}

func (s *Component) scheduledTodoSaveFailed(ctx context.Context, task Task, run ScheduleRun, cause error, committed *ScheduleTodoAssessment) {
	s.logf("task %s run %s: save to-do progress: %v", task.ID, run.ID, cause)
	detail := i18n.T(s.lang(ctx), "assistant-schedule.todo_save_failed", i18n.Args{
		"name": task.LabelIn(s.lang(ctx)), "error": strings.ReplaceAll(cause.Error(), "\x00", ""),
	})
	if sc, err := s.LockedSchedule(ctx); err == nil {
		if j := slices.IndexFunc(sc.Runs, func(r ScheduleRun) bool { return r.ID == run.ID }); j >= 0 {
			result := ScheduleTodoAssessment{TodoID: task.TodoID, State: "error", Reason: detail}
			if committed != nil {
				result = *committed
			}
			sc.Runs[j].TodoProgress = &result
			if s.store() != nil {
				if err := s.saveSingleRunUpsertLocked(ctx, sc, sc.Runs[j], func(r ScheduleRun) bool { return r.ID == run.ID }, func(r *ScheduleRun) {
					cp := result
					r.TodoProgress = &cp
				}); err != nil {
					s.logf("task %s run %s: save progress error: %v", task.ID, run.ID, err)
				}
			}
		}
		sc.Mu.Unlock()
	}
	s.BroadcastSchedule()
	s.host.SignalScheduledTodoSaveFailed(task, run, detail)
}

func (s *Component) EscalateScheduledTodo(ctx context.Context, task Task, run ScheduleRun, result ScheduleTodoAssessment) {
	progress, ok := s.host.RaiseScheduledTodo(ctx, task, run, result)
	if !ok {
		return
	}
	sc, err := s.LockedSchedule(ctx)
	if err != nil {
		return
	}
	defer sc.Mu.Unlock()
	if i := sc.IndexLocked(task.ID); i >= 0 && sc.Tasks[i].TodoProgress != nil && sc.Tasks[i].TodoProgress.Run == run.ID {
		tasks := slices.Clone(sc.Tasks)
		tasks[i].TodoProgress = &progress
		if err := s.SaveLocked(sc, tasks); err != nil {
			s.logf("task %s: save no-progress escalation: %v", task.ID, err)
		}
	}
}
