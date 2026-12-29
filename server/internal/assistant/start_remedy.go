package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A supervised task whose agent did not start because the new tab's shell stopped on a question (shell_waiting) or
// the agent's own screen stopped before it was ready (agent_start_stalled) keeps that tab on its computer for a while
// (node/shellsettle.go, #2570). Its start is not failed yet: the task is "remedying" (PlanTask.Start), the
// supervisor hears of it with the tab's screen. Only an authorized conversation (startRemedyAllowed) can
// use task_start_screen, task_start_keys or task_retry in it. Finishing an independent review leaves the
// kept tab to the owner until expiry. A capable supervisor can give up at turn end. The hub never chooses
// an answer. Each step appears in the task feed (#2365), without the terminal's screen.

// startRemedyRetries is how many times the assistant may start a task again after its agent did not start.
const startRemedyRetries = 3

// StartRemedy is a task's start being remedied, or how that ended.
type StartRemedy struct {
	State   string    `json:"state"`             // remedying, started, failed
	Attempt int       `json:"attempt,omitempty"` // the assistant's retries so far
	By      string    `json:"by,omitempty"`      // who acted last: assistant, user, hub
	Machine string    `json:"machine,omitempty"` // the machine id of the kept tab
	Pane    string    `json:"pane,omitempty"`    // the kept tab, while remedying
	Until   time.Time `json:"until,omitzero"`    // until when the computer keeps it
	Code    string    `json:"code,omitempty"`    // why it did not start: shell_waiting, agent_start_stalled…
	Reason  string    `json:"reason,omitempty"`  // the same in the user's language
	At      time.Time `json:"at"`                // when it last changed
}

// StartRemedy.State values.
const (
	remedying     = "remedying"
	remedyStarted = "started"
	remedyFailed  = "failed"
)

// feedStartRemedy is a step of a start being remedied (ref: the todo; body: startRemedyBody).
const feedStartRemedy = "start_remedy"

// startRemedyBody is a start_remedy feed item: what was done (screen, keys, retry) and how it ended (started,
// gave_up), by whom, and why in the user's words. Keys and text are what was typed; the screen read is not kept.
type startRemedyBody struct {
	Action     string   `json:"action"`
	By         string   `json:"by"`
	Attempt    int      `json:"attempt,omitempty"`
	Keys       []string `json:"keys,omitempty"`
	Text       string   `json:"text,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Suggestion string   `json:"suggestion,omitempty"`
	// LauncherFrom, LauncherTo: a retry on another launcher of the same computer (start_retry_launcher.go, #10365).
	LauncherFrom string `json:"launcher_from,omitempty"`
	LauncherTo   string `json:"launcher_to,omitempty"`
	// Choice: the id of the answer the owner gave the tab's startup question from the app (start_answer.go, #10365):
	// typed into the tab (action answer), or not, the question having left the tab's last line before it came
	// (answer_not_typed: answered at the computer, or gone by itself).
	Choice string `json:"choice,omitempty"`
}

// beginRemedy makes task t's failed start one being remedied instead of failing it, when it can be: a supervised
// task, a refusal that kept its tab (pane, kept_until in args) and retries left. It records why on the plan task and
// tells the supervisor (taskNotice, failed). false: the start fails as before.
func (s *Service) beginRemedy(ctx context.Context, planID string, i int, t PlanTask, err error, code string, args map[string]string, reason string) bool {
	pane, until := startfailure.KeptTab(code, args, time.Now())
	if pane == "" {
		return false
	}
	todo, ok := s.todoNow(t.TodoID)
	if !ok || todo.Supervision == nil || todo.DoneAt != nil || s.agentSupervised(todo) { // a task leader's agent has no start remedies
		return false
	}
	attempt := 0
	if t.Start != nil {
		attempt = t.Start.Attempt
	}
	if attempt >= startRemedyRetries {
		return false
	}
	m, ok := s.machineByName(ctx, t.Machine)
	if !ok {
		return false
	}
	r := &StartRemedy{State: remedying, Attempt: attempt, By: "hub", Machine: m.ID, Pane: pane, Until: until,
		Code: code, Reason: reason, At: time.Now().UTC()}
	if perr := s.patchPlanTask(ctx, planID, i, func(pt *PlanTask) {
		pt.Error = err.Error()
		pt.ErrorCode, pt.ErrorArgs = code, args
		pt.Start = r
	}); perr != nil {
		s.logf("task %s: remedy: %v", t.TodoID, perr)
		return false
	}
	s.logf("task %s: did not start (%s); its tab %s is kept until %s for the supervisor", t.TodoID, code, r.Pane, until.Format(time.RFC3339))
	if s.independentFollowup(s.settings(ctx), superviseSignal{Todo: todo.ID, Kind: sigFailed, Remedying: true}) {
		text := startfailure.OwnerNotice(s.lang(ctx), todo.Title, until.In(s.location(ctx)))
		if _, err := s.appendFeedOnce(ctx, "feed_start_wait_"+todo.ID+"_"+strconv.FormatInt(until.Unix(), 10), todo.Origin, feedNotice, todo.ID, noticeBody{Text: text}); err != nil {
			s.logf("task %s: start prompt notice: %v", todo.ID, err)
		}
	}
	s.taskStartFailed(ctx, todo, t.Machine, r, reason)
	return true
}

// remedyOf is the plan task of todo id whose start is being remedied, with its plan and index: the plan that binds it
// now (currentPlanAssignment), also for a to-do a plan took over through todo_id, which has no plan id of its own (#8770).
func (s *Service) remedyOf(ctx context.Context, id string) (Todo, *TaskPlan, int, error) {
	todo, ok := s.todoNow(id)
	if !ok {
		return Todo{}, nil, 0, db.ErrTodoNotFound
	}
	p, i, err := s.currentPlanAssignment(ctx, todo)
	return todo, p, i, err
}

// startRemedyAllowed gives main the override and uses the task's recorded owner for other conversations (#17273).
// Archive and former-main checks also deny old side conversations while a handover is pending.
func (s *Service) startRemedyAllowed(ctx context.Context, self string, todo Todo) bool {
	if s.isMain(ctx, self) {
		return true
	}
	if self == "" || supervisorOf(todo) != self || s.isBackground(ctx, self) {
		return false
	}
	_, _, agent := parseLeaderRef(self)
	return !agent && (s.supervisionRoleOf(ctx, self).IsLeader() || !isFormerMain(s.settings(ctx), self) && !s.archive().Has(self))
}

// Only a delivered failure permits a same-launcher retry during that review.
func (s *Service) independentRetry(ctx context.Context, self string, t Todo) bool {
	base := s.supervisionHoldKey(ctx, self)
	if !t.failedStart() || !s.independentFollowup(s.settings(ctx), superviseSignal{Todo: t.ID, Kind: sigFailed}) || !s.backgroundSupervises(ctx, base, t) {
		return false
	}
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	hold := b.holds[base]
	return !hold.PushReleased && hold.active(time.Now()) && b.retryReceipts.Allows(base, hold.RelayID, t.ID, *t.DoneAt)
}

// remedyForTool checks the current supervisor after looking up the plan, which can overlap a handover.
func (s *Service) remedyForTool(ctx context.Context, self, id string, retry bool) (Todo, *TaskPlan, int, error) {
	todo, p, i, err := s.remedyOf(ctx, strings.TrimSpace(id))
	if err != nil {
		return todo, nil, 0, err
	}
	current, ok := s.todoNow(todo.ID)
	if !ok {
		return Todo{}, nil, 0, db.ErrTodoNotFound
	}
	if s.startRemedyAllowed(ctx, self, current) || retry && startfailure.ReviewerCanRetry(p.Tasks[i].ErrorCode, p.Tasks[i].ErrorArgs) && s.independentRetry(ctx, self, current) {
		return current, p, i, nil
	}
	if supervisor := supervisorOf(current); s.startRemedyAllowed(ctx, supervisor, current) && !s.isMain(ctx, supervisor) {
		return current, nil, 0, errors.New("only the main conversation or the task's current supervising conversation can act on this failed start. Ask either conversation to do it")
	}
	return current, nil, 0, errors.New("only the main conversation can act on this failed start. Ask the main conversation to do it")
}

// remedyTool also checks that the task is in the state for kept-tab tools.
func (s *Service) remedyTool(ctx context.Context, self, id string) (Todo, *TaskPlan, int, *StartRemedy, error) {
	todo, p, i, err := s.remedyForTool(ctx, self, id, false)
	if err != nil {
		return todo, nil, 0, nil, err
	}
	r := p.Tasks[i].Start
	if r == nil || r.State != remedying {
		return todo, p, i, r, fmt.Errorf("task %s is not waiting for its start to be remedied", todo.ID)
	}
	return todo, p, i, r, nil
}

// toolTaskStartScreen is task_start_screen: the last lines of the tab task todo_id's agent did not start in.
func (s *Service) toolTaskStartScreen(ctx context.Context, self string, args json.RawMessage) (string, error) {
	id, reason, err := startfailure.ReadScreen(args)
	if err != nil {
		return "", err
	}
	todo, p, _, r, err := s.remedyTool(ctx, self, id)
	if err != nil {
		return "", err
	}
	if !time.Now().Before(r.Until) {
		return "", errors.New("the tab is no longer kept: start again with task_retry, which opens a new one")
	}
	var scr struct {
		Text   string `json:"text"`
		Status string `json:"status"`
	}
	if err := s.call(ctx, r.Machine, "session.screen", map[string]any{"session_id": "pane:" + r.Pane, "lines": 30}, &scr); err != nil {
		return "", err
	}
	if scr.Status == proto.StatusOffline {
		return "", errors.New("the tab is gone: start again with task_retry, which opens a new one")
	}
	s.remedyStep(ctx, p.Conversation, todo.ID, startRemedyBody{Action: "screen", By: "assistant", Reason: reason})
	return strings.TrimRight(scr.Text, "\n"), nil
}

// toolTaskStartKeys is task_start_keys: text and keys typed into the tab task todo_id's agent did not start in, with
// why. The computer takes them only while it keeps that tab and no agent runs there.
func (s *Service) toolTaskStartKeys(ctx context.Context, self string, args json.RawMessage) (string, error) {
	id, reason, text, keys, err := startfailure.ReadKeys(args)
	if err != nil {
		return "", err
	}
	todo, p, _, r, err := s.remedyTool(ctx, self, id)
	if err != nil {
		return "", err
	}
	if err := s.call(ctx, r.Machine, "start.keys", map[string]any{"pane": r.Pane, "text": text, "keys": keys}, nil); err != nil {
		return "", err
	}
	s.remedyStep(ctx, p.Conversation, todo.ID, startRemedyBody{Action: "keys", By: "assistant", Keys: keys, Text: text, Reason: reason})
	return "typed; read the tab again with task_start_screen, then task_retry to start the agent in it", nil
}

// toolTaskRetry validates the caller and reason. An authorized launcher switch opens a new tab (#10365).
// A kept start can resume in its original tab. The supervisor hears how the attempt ends.
func (s *Service) toolTaskRetry(ctx context.Context, self string, args json.RawMessage) (string, error) {
	id, reason, launcher, model, err := startfailure.ReadRetry(args)
	if err != nil {
		return "", err
	}
	todo, p, i, err := s.remedyForTool(ctx, self, id, launcher == "" && model == "")
	if err != nil {
		return "", err
	}
	with := retryWith{launcher: launcher, model: model}
	if s.isBackgroundSession(ctx, self) && todo.failedStart() {
		with.failedAt = *todo.DoneAt
	}
	return s.retryRemedy(ctx, todo, p, i, with, reason)
}

func (s *Service) retryRemedy(ctx context.Context, todo Todo, p *TaskPlan, i int, with retryWith, reason string) (string, error) {
	pt := p.Tasks[i]
	if with.by == "user" && (pt.Queue != nil || s.tasks.starts.TaskStartOnWay(todo.ID)) {
		return "", errRemedyStarting
	}
	if pt.RequestGate != "" || s.planRequestGate(pt) != "" {
		return "", i18n.Err("assistant-tasks.request_new_plan")
	}
	pt.Permission = strings.TrimSpace(pt.Permission)
	remedied := pt.Start != nil && pt.Start.State == remedying && !todo.failedStart()
	if todo.DoneAt == nil && !todoHasActiveAgent(todo) && (pt.reconnectQueued() || pt.startAttempt != nil && !remedied) {
		if out, err := retryUnsettledStart(ctx, s, todo, p, i, with.launcher); out != "" || err != nil {
			return out, err
		}
		todo, _ = s.todoNow(todo.ID) // failed now: started again below
	}
	attempt := 1
	if pt.Start != nil {
		attempt = pt.Start.Attempt + 1
	}
	if attempt > startRemedyRetries && pt.startAttempt == nil { // a kept key asks after the same start: not one more
		return "", fmt.Errorf("already started again %d times: tell the user why it does not start and what to check", startRemedyRetries)
	}
	from := s.ranLauncher(ctx, pt) // what the failed start ran, which a tier or a policy may have chosen
	step := startRemedyBody{Action: "retry", By: cmp.Or(with.by, "assistant"), Attempt: attempt, Reason: reason}
	switch {
	case remedied:
		if pt.Queue != nil {
			return "", fmt.Errorf("it is already queued to start (%s): wait for that attempt to finish or fail before retrying", cmp.Or(pt.Queue.Key, "admission"))
		}
		if pt.Machine == "" {
			if with.launcher == "" && with.model != "" {
				return "", i18n.Err("assistant-tasks.retry_model_without_launcher")
			}
			if err := models.CheckModelID(with.model); err != nil {
				return "", err
			}
			q := s.pendingPlacementQueueEntry(ctx, p.ID, 1, 0, s.placementNow())
			q.Retry = true
			var savedPlacement *placement
			if err := s.patchPlanTask(ctx, p.ID, i, func(t *PlanTask) {
				if with.launcher != "" {
					t.Launcher, t.Model, t.Tier = with.launcher, with.model, ""
					t.LauncherDefaultModel = with.model == ""
					t.Effort, t.Speed, t.Runtime, t.Channel, t.Host = models.RetrySwitchBinding(t.Effort, t.Speed, t.Runtime, t.Channel, t.Host, from, with.launcher)
				}
				t.Queue = &q
				t.Placement = nil
				t.Placement = queuedPlacement(*t, &q)
				savedPlacement = t.Placement
				if t.Start != nil {
					t.Start.Attempt, t.Start.By, t.Start.At = attempt, "assistant", time.Now().UTC()
				}
				t.WorkspaceError = nil
				t.Error, t.ErrorCode, t.ErrorArgs, t.RetryWith = "", "", nil, nil
			}); err != nil {
				return "", err
			}
			if savedPlacement != nil {
				s.savePlacement(ctx, savedPlacement)
			}
			if with.launcher != "" && with.launcher != from {
				step.LauncherFrom, step.LauncherTo = from, with.launcher
			}
			s.remedyStep(ctx, p.Conversation, todo.ID, step)
			s.logf("task %s: retrying its start via placement queue (plan %s)", todo.ID, p.ID)
			s.onPendingPlacementEnqueued(ctx, p.ID, todo.ID, 1)
			return startfailure.RetryReceipt("", step.LauncherTo, attempt, startRemedyRetries), nil
		}
	case todo.failedStart(): // failed for good: reopened, in a new tab
		// Marked first: the start retryTask runs reads its task as the plan has it, and tells the supervisor how it ends.
		prev := pt.Start
		mark := &StartRemedy{State: remedying, Attempt: attempt, By: "assistant", Reason: todo.StartError, At: time.Now().UTC()}
		if err := s.patchPlanTask(ctx, p.ID, i, func(pt *PlanTask) { pt.Start = mark }); err != nil {
			return "", err
		}
		// Nothing started (another start is on its way, the owner's Retry say, or it started since): the mark goes
		// again, while it is still this call's, so no remedy is left waiting for a start that is not this one, and
		// nothing says it moved launcher.
		_, started, err := s.retryTaskStart(ctx, todo.ID, with)
		if err != nil || !started {
			_ = s.patchPlanTask(ctx, p.ID, i, func(pt *PlanTask) {
				if r := pt.Start; r != nil && r.State == mark.State && r.Attempt == mark.Attempt && r.At.Equal(mark.At) {
					pt.Start = prev
				}
			})
			if err == nil {
				err = errors.New("it is starting again already, or it started since: nothing was started (nor moved to another launcher); how that start ends comes as a supervision message")
			}
			return "", err
		}
		if with.launcher != "" && with.launcher != from {
			step.LauncherFrom, step.LauncherTo = from, with.launcher
		}
		s.remedyStep(ctx, p.Conversation, todo.ID, step)
		return startfailure.RetryReceipt("", step.LauncherTo, attempt, startRemedyRetries), nil
	default:
		return "", fmt.Errorf("task %s did not fail to start", todo.ID)
	}
	if with.launcher != "" {
		m, ok := s.machineByName(ctx, pt.Machine)
		if !ok {
			return "", i18n.Err("assistant-tasks.no_machine", i18n.Args{"machine": strconv.Quote(pt.Machine)})
		}
		if err := s.retryOn(ctx, &pt, m, with); err != nil {
			return "", err
		}
	} else {
		pt.RetryFromAgent, pt.RetryFromAllowAll = "", false
		if m, ok := s.machineByName(ctx, pt.Machine); ok {
			s.rememberRetryFrom(ctx, &pt, m, from)
		}
	}
	st, claimed := s.tasks.starts.Claim(todo.ID)
	if !claimed {
		return "", errRemedyStarting
	}
	moved := pt.Launcher != p.Tasks[i].Launcher || pt.Model != p.Tasks[i].Model || pt.Tier != p.Tasks[i].Tier // retryOn pinned another launch or cleared its tier
	switched := pt.Launcher != p.Tasks[i].Launcher && pt.Launcher != from                                     // not the launcher that failed
	inPane := ""
	if time.Now().Before(pt.Start.Until) && !switched && pt.Model == p.Tasks[i].Model {
		inPane = pt.Start.Pane // another launcher starts in a new tab: an agent of the old one may hold the kept tab
	}
	if _, err := s.editPlanTask(ctx, p.ID, i, nil, func(t *PlanTask) error {
		if t.TodoID != todo.ID || t.Start == nil || t.Start.State != remedying || !t.Start.At.Equal(pt.Start.At) || t.Start.Pane != pt.Start.Pane || t.Start.Attempt != pt.Start.Attempt || t.Queue != nil {
			return errAnswerNotWaiting
		}
		if pane, until := startfailure.KeptTab(t.ErrorCode, t.ErrorArgs, time.Now()); with.by == "user" &&
			(inPane == "" || pane != inPane || !until.Equal(t.Start.Until) || t.Start.Machine != pt.Start.Machine || t.Machine != pt.Machine) {
			return errAnswerTabGone
		}
		if moved {
			t.Launcher, t.Model, t.Tier, t.Effort, t.Speed, t.Runtime, t.Channel, t.Host, t.Permission, t.Why = pt.Launcher, pt.Model, pt.Tier, pt.Effort, pt.Speed, pt.Runtime, pt.Channel, pt.Host, pt.Permission, pt.Why
		}
		if with.launcher != "" {
			t.LauncherDefaultModel = pt.LauncherDefaultModel
			// Persist retryOn's settled binding and snapshot (a policy/tier may have run another launcher).
			t.Effort, t.Speed, t.Runtime, t.Channel, t.Host, t.Resolved = pt.Effort, pt.Speed, pt.Runtime, pt.Channel, pt.Host, pt.Resolved
		}
		t.RetryFromAgent, t.RetryFromAllowAll = pt.RetryFromAgent, pt.RetryFromAllowAll
		next := *t.Start
		next.Attempt, next.By, next.At = attempt, step.By, time.Now().UTC()
		t.Start = &next
		t.WorkspaceError = nil
		t.Error, t.ErrorCode, t.ErrorArgs, t.RetryWith = "", "", nil, nil
		return nil
	}); err != nil {
		s.tasks.starts.Finish(st, proto.Session{}, false)
		return "", err
	}
	if switched {
		step.LauncherFrom, step.LauncherTo = from, pt.Launcher
	}
	s.remedyStep(ctx, p.Conversation, todo.ID, step)
	start := *pt.Start
	start.Attempt, start.By = attempt, step.By
	pt.Start = &start
	pt.inPane = inPane
	pt.startClaim = st
	s.startPlanTaskAsync(p.ID, p.Conversation, i, pt, true, nil)
	return startfailure.RetryReceipt(inPane, step.LauncherTo, attempt, startRemedyRetries), nil
}

// retryUnsettledStart is task_retry on an open task whose start has no outcome yet. One that waits for its computer is
// tried now. One nothing is running for any more (its hub stopped, or could not record how it ended) is a failed start:
// recorded as one, with "", for toolTaskRetry to start again under the same key.
func retryUnsettledStart(ctx context.Context, s *Service, todo Todo, p *TaskPlan, i int, launcher string) (string, error) {
	starting := fmt.Errorf("task %s did not fail to start: %s", todo.ID, startfailure.StartingAgain)
	if s.taskStartInFlight(todo.ID) {
		return "", starting
	}
	if p.Tasks[i].reconnectQueued() {
		if launcher != "" { // the computer may have the start already
			return "", i18n.Err("assistant-tasks.start_outcome_unknown")
		}
		_, started, err := s.retryReconnectStart(ctx, p, i)
		if err == nil && !started {
			err = starting
		}
		return "starting again on the computer it waited for; how it ends comes as a supervision message", err
	}
	st, claimed := s.tasks.starts.Claim(todo.ID)
	if !claimed {
		return "", starting
	}
	defer s.tasks.starts.Finish(st, proto.Session{}, false)
	_, err := s.failTodoIf(ctx, todo.ID, i18n.T(s.lang(ctx), "assistant-tasks.start_interrupted"), func(t Todo) bool { return !todoHasActiveAgent(t) })
	return "", err
}

// remedyStep writes a start_remedy item into conversation's feed for todo.
func (s *Service) remedyStep(ctx context.Context, conversation, todo string, b startRemedyBody) {
	if _, err := s.appendFeed(ctx, conversation, feedStartRemedy, todo, b); err != nil {
		s.logf("task %s: remedy step: %v", todo, err)
	}
}

// remedyStarted: task t's start that was being remedied started after all.
func (s *Service) remedyStarted(ctx context.Context, planID, conversation string, i int, t PlanTask) {
	if t.Start == nil || t.Start.State != remedying {
		return
	}
	_ = s.patchPlanTask(ctx, planID, i, func(pt *PlanTask) {
		if pt.Start != nil {
			st := *pt.Start
			st.State, st.Pane, st.At = remedyStarted, "", time.Now().UTC()
			pt.Start = &st
		}
	})
	s.remedyStep(ctx, conversation, t.TodoID, startRemedyBody{Action: "started", By: cmp.Or(t.Start.By, "assistant"), Attempt: t.Start.Attempt})
	// The supervisor tells the user it started after all, and why it had not.
	s.signal(superviseSignal{Todo: t.TodoID, Machine: t.Machine, Kind: sigStarted, Key: fmt.Sprintf("retry %d", t.Start.Attempt),
		Detail: t.Start.Reason, At: time.Now()})
}

// giveUpStart fails task todo's start that was being remedied for good, as a start that could not be remedied fails:
// its start_error, the failed receipt, the bot's report. told: the user heard of it in the main conversation; else
// the hub tells them itself there and pushes it (failedStartNotice). It returns the plan whose edit was attempted.
func (s *Service) giveUpStart(ctx context.Context, id, by string, told bool) string {
	todo, p, i, err := s.remedyOf(ctx, id)
	if err != nil {
		return ""
	}
	pt := p.Tasks[i]
	if pt.Start == nil || pt.Start.State != remedying || s.tasks.starts.TaskStartOnWay(id) || pt.Queue != nil {
		return ""
	}
	reason := cmp.Or(pt.Start.Reason, pt.Error)
	if err := s.failTodo(ctx, id, reason, pt.run); err != nil {
		s.logf("task %s: fail: %v", id, err)
		return ""
	}
	if err := s.patchPlanTask(ctx, p.ID, i, func(t *PlanTask) {
		if t.Start != nil {
			t.Start.State, t.Start.By, t.Start.At = remedyFailed, by, time.Now().UTC()
		}
	}); err != nil {
		s.logf("task %s: give up its start: %v", id, err)
		return p.ID
	}
	s.tasks.mu.Lock()
	s.tasks.receipted[id] = time.Now()
	s.tasks.mu.Unlock()
	s.remedyStep(ctx, p.Conversation, id, startRemedyBody{Action: "gave_up", By: by, Attempt: pt.Start.Attempt, Reason: reason})
	_, _ = s.appendFeed(ctx, p.Conversation, feedReceipt, id, receiptBody{Title: pt.Title, State: "failed",
		Summary: i18n.T(s.lang(ctx), "assistant-tasks.failed_start", i18n.Args{"reason": reason})})
	if t, ok := s.todoNow(id); ok {
		todo = t
	}
	s.taskReport(todo, reportFailed, pt.Machine, [2]string{}, reason, nil)
	if !told {
		s.failedStartNotice(ctx, p.Conversation, todo, pt.Machine, reason)
	}
	return p.ID
}

// failedStartNotice tells the user in conversation that task t did not start, and why, and pushes it when no
// conversation supervises t: what the hub says itself when the supervision turn that saw the failure did not (#2570).
func (s *Service) failedStartNotice(ctx context.Context, conversation string, t Todo, machine, reason string) {
	text := i18n.T(s.lang(ctx), "assistant-tasks.start_remedy_notice", i18n.Args{"title": t.Title, "reason": reason})
	if _, err := s.appendFeedOnce(ctx, "feed_start_"+randomHex(4)+"_"+t.ID, conversation, feedNotice, "", noticeBody{Text: text}); err != nil { // the id: ExtensionFeed
		s.logf("task %s: notice: %v", t.ID, err)
	}
	if t.Supervision != nil && t.Supervision.Supervisor != "" {
		return // its supervisor gave up on the start (or had no remedy left): the owner hears only what it passes up
	}
	s.notifyTaskFailed(ctx, t, machine, reason)
}

// remedyWatch fails for good the starts being remedied whose tab is no longer kept and that are not starting again:
// on the supervisor's tick, so a hub restarted meanwhile catches up. history is the sweep's one read of the plans
// (planHistoryOnce): it only picks the starts to give up, and giveUpStart rechecks the binding before writing.
func (s *Service) remedyWatch(ctx context.Context, t Todo, now time.Time, history func(context.Context) ([]*TaskPlan, error)) string {
	if len(t.Agents) > 0 || t.DoneAt != nil {
		return ""
	}
	p, i, err := s.currentPlanAssignmentIn(ctx, t, history)
	if err != nil {
		return ""
	}
	if r := p.Tasks[i].Start; r != nil && r.State == remedying && p.Tasks[i].Queue == nil && !r.Until.IsZero() && now.After(r.Until) {
		return s.giveUpStart(ctx, t.ID, "hub", false)
	}
	return ""
}

// failSeen is a failed start a supervision message carried: when it was put into the message, and the conversation
// the message is for ("" when it is not known: any held conversation's turn then ends it, as before #4927).
type failSeen struct {
	at time.Time
	to string
}

// remedySeen marks that a supervision message about todo's failed start was written at at; who it is for stays as
// remedyGoesTo noted it.
func (s *Service) remedySeen(todo string, at time.Time) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	v := b.failSeen[todo]
	v.at = at
	b.failSeen[todo] = v
}

// remedyGoesTo notes conversation to as the one that gets the failed starts among the signals list, before their
// entries are written (remedyEntry): only its turn ends what is left of them (remedyTurnEnded). Another held
// conversation's turn, a leader's or the background supervisor's, has not seen the failure and ends nothing.
func (s *Service) remedyGoesTo(to string, list []superviseSignal) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	b.init()
	now := time.Now()
	for _, g := range list {
		if g.Kind == sigFailed {
			b.failSeen[g.Todo] = failSeen{at: now, to: to}
		}
	}
}

// Only a matching turn can finish a remedy. A reviewer without terminal access leaves it for the owner.
func (s *Service) remedyTurnEnded(ctx context.Context, id string) supervisionEnd {
	end := s.endSupervisionTurn(ctx, id, time.Now(), false)
	if end.hold.receipt == nil && !s.endedSupervisionMatches(ctx, id, end) {
		end.hold = supervisionHold{}
	}
	end.resolved(func(done supervisionEnd) { s.remedyFinishedStarts(ctx, done) })
	return end
}

func (s *Service) remedyFinishedStarts(ctx context.Context, end supervisionEnd) {
	if end.interrupted || end.hold.At.IsZero() {
		return
	}
	b := &s.supervise
	b.mu.Lock()
	var due []string
	for todo, seen := range b.failSeen {
		if seen.to != "" && seen.to != end.key {
			continue // another conversation's message carried it
		}
		if !end.hold.At.Before(seen.at) {
			due = append(due, todo)
			delete(b.failSeen, todo)
		}
	}
	b.mu.Unlock()
	for _, todo := range due {
		t, ok := s.todoNow(todo)
		if !ok {
			continue
		}
		if t.DoneAt == nil {
			// The independent reviewer cannot operate a kept terminal. The owner and the expiry watch retain it.
			if !s.isBackground(ctx, end.key) && !s.independentFollowup(s.settings(ctx), superviseSignal{Todo: todo, Kind: sigFailed, Remedying: true}) {
				s.giveUpStart(ctx, todo, "assistant", end.hold.Visible)
			}
			continue
		}
		if t.StartError != "" && !end.hold.Visible && !t.Cancelled() {
			s.failedStartNotice(ctx, t.Origin, t, "", t.StartError)
		}
	}
}

// remedyEntry fills a supervision message's entry for task t's failed start with its kept tab (until when, the
// question, the screen, the retries left) while it is being remedied, and marks the failure as told to the
// supervisor (remedySeen).
func (s *Service) remedyEntry(ctx context.Context, t Todo, e *prompts.SuperviseEntry) {
	s.remedySeen(t.ID, time.Now())
	_, p, i, err := s.remedyOf(ctx, t.ID)
	if err != nil {
		return
	}
	pt := p.Tasks[i]
	e.RetryWith = pt.RetryWith
	if pt.ErrorCode == proto.CodeAgentStartStalled {
		// What the agent's screen showed when it stopped (a dialog the computer does not know, every choice of it), as
		// its rows: the failure's reason is one clipped line. Also for a start that failed for good, whose tab is gone.
		e.Screen = strings.TrimRight(pt.ErrorArgs["screen"], "\n")
	}
	r := pt.Start
	if r == nil || r.State != remedying || !time.Now().Before(r.Until) {
		return
	}
	e.KeptUntil = r.Until.In(s.location(ctx)).Format("15:04")
	e.Question, e.Screen = pt.ErrorArgs["line"], strings.TrimRight(pt.ErrorArgs["screen"], "\n")
	e.RetriesLeft = startRemedyRetries - r.Attempt
	if r.Code == proto.CodeShellWaiting {
		e.Detail = "" // the question says it, with the screen
	}
}
