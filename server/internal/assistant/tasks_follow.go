package assistant

import (
	"cmp"
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/limitwait"
	"github.com/nwverse/persona/server/internal/assistant/models"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptfeedback"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/linkroles"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	quietbook "github.com/nwverse/persona/server/internal/assistant/task/quiet"
	"github.com/nwverse/persona/server/internal/assistant/task/reports"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/softfail"
)

// ---- following a task's agents ----

// taskAgents are the sessions of t's active agents, as the clients see them (with state).
func (s *Service) taskAgents(ctx context.Context, t Todo) []proto.Session {
	return s.taskAgentsIn(ctx, t, machineSessions{})
}

// machineSessions are the machines' session lists read so far in one pass over many tasks (taskAgentsIn), by
// machine: each machine is listed once for all of them, not once per task (#3029). A failed read is kept too.
type machineSessions map[string]machineList

type machineList struct {
	list []proto.Session
	err  error
}

var findListedSession = taskapp.FindListedSession

func (s *Service) resolveTaskSession(ctx context.Context, machine, id string) (proto.Session, string, bool) {
	return taskapp.ResolveTaskSession(ctx, machine, id, s.session, s.sessions)
}

func (s *Service) taskAgentsIn(ctx context.Context, t Todo, lists machineSessions) []proto.Session {
	var active [][2]string
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			active = append(active, [2]string{a.MachineID, a.SessionID})
		}
	}
	return s.taskVisibility().Rows(taskapp.TaskAgentsIn(ctx, active,
		func(m string) ([]proto.Session, error, bool) { l, ok := lists[m]; return l.list, l.err, ok },
		func(m string, list []proto.Session, err error) { lists[m] = machineList{list: list, err: err} },
		s.sessions))
}

// sessionsReachedState lists machine's sessions, retrying a dropped or offline link a bounded number of times within
// ctx. reached is false when the node could not be asked after the retries: the caller must not read that as
// "the machine has no sessions". ErrNoDevice is deliberately different: the hub itself answers that it has no
// such machine (it was removed from the hub's configuration), a definite answer rather than a flaky node — an
// agent registered on a machine the hub no longer knows cannot still be waiting, so it answers with an empty
// list and reached true. Retrying it would spend the budget and wrongly keep a needs notice for a machine gone
// for good.
func (s *Service) reachBounds() (int, time.Duration, time.Duration) {
	return cmp.Or(max(s.tasks.reachAttempts, 0), agentReachAttempts),
		cmp.Or(max(s.tasks.reachBackoff, 0), agentReachBackoff),
		cmp.Or(max(s.tasks.reachMax, 0), agentReachMax)
}

func (s *Service) machineFresh(machine string) bool {
	return logicalhistory.CurrentConnectionFresh(s.devs, machine)
}

func (s *Service) sessionsReachedState(ctx context.Context, machine string) (list []proto.Session, reached, gone bool) {
	if s.devs != nil {
		if _, ok := s.devs.Summary(machine); !ok {
			return nil, true, true
		}
		if !s.machineFresh(machine) {
			return nil, false, false
		}
	}
	attempts, backoff, _ := s.reachBounds()
	return taskapp.SessionsReachedState(ctx, attempts, backoff, func(c context.Context) ([]proto.Session, error) { return s.sessions(c, machine) }, func(err error) bool { return errors.Is(err, ErrNoDevice) })
}

func (s *Service) taskAgentsReached(ctx context.Context, t Todo) (agents []proto.Session, reached bool) {
	_, _, maxWait := s.reachBounds()
	var active [][2]string
	for _, a := range t.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			active = append(active, [2]string{a.MachineID, a.SessionID})
		}
	}
	agents, reached = taskapp.TaskAgentsReached(ctx, maxWait, active, s.sessionsReachedState, func(c context.Context, m, sid string) bool {
		return s.probeUnlistedSession(c, m, sid, false) != sessionPresenceMissing
	})
	return s.withPersonWait(agents), reached
}

func (s *Service) taskNeedsRecheck(ctx context.Context, t Todo) (waits, known bool) {
	agents, reached := s.taskAgentsReached(ctx, t)
	return reached && taskapp.AnySessionWaiting(agents), reached
}

// taskWaits: one of t's agents still waits for the user. A machine the recheck cannot reach is not an answer: it
// is taken as still waiting, so a needs notice is never dropped on a transient RPC failure.
func (s *Service) taskWaits(ctx context.Context, t Todo) bool {
	waits, known := s.taskNeedsRecheck(ctx, t)
	return waits || !known
}

const (
	ignoredClosedStart = "task %s: accepted; its agent works again, but nothing was sent for the task: left closed"
	droppedClosedEnd   = "task %s: closed; its agent %s/%s ended a turn: dropped"
)

const maxClosedTurnLogs = 256

type closedTurnLog struct {
	todo, machine, session string
	doneAt                 time.Time
	format                 string
}

func (ts *tasksState) firstClosedTurnLog(t *Todo, machine, session string, format string) bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return taskapp.TrackClosedTurnLog(&ts.closedTurnLogs, closedTurnLog{todo: t.ID, machine: machine, session: session, doneAt: t.DoneAt.UTC(), format: format}, maxClosedTurnLogs)
}

// taskWorking: one of the task's agents started a turn. The agent of a task the hub closed meanwhile (judged done,
// accepted) works on it again — sent more by agent_send, which resumes a closed one, or by the user: the task is open
// again first, as a change asked for on its "Please verify" card reopens it (#3457), so this turn is followed
// (interrupted or done receipt, judgment) and the task shows in progress, not done (#5892). An accepted task opens
// again only for what its conversation sent (closedTurnReopens; once the node took that send, the send opened it
// already, agentSendNote.sent); any other turn leaves it closed, and its end makes nothing of it either (settleTurn
// follows open tasks only). A turn that starts while such a send is still out waits for its answer (closedTurnHeld).
func (s *Service) taskWorking(ctx context.Context, mid, sid string, row turns.StartRow) {
	ctx, leave, in := s.tasks.judging.Track(codereview.WithTurnStartSource(ctx, mid, sid), "")
	if !in {
		return // stopped for good: the next service follows the turn (no reopening, no sends of more written)
	}
	defer leave()
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	t, ok := s.taskOf(ctx, mid, sid)
	if ok && s.tasks.turns.StartBeforeTaken(t.ID, mid, sid, row) {
		// Listed before the turn it began ended, and handled after that end was taken up: no new stretch, which would
		// put the judgment being made for that turn out of date and have it judged again (#13711).
		s.logf("task %s: its agent %s/%s's start came after the turn it began was taken up: no new stretch", t.ID, mid, short(sid))
		return
	}
	if ok && deferUnconfirmedListStart(ctx, s, t, mid, sid, row, t.Supervision != nil && (taskapp.ShouldMarkSupervisionResumed(t.Supervision.State, len(t.Supervision.Reviews), t.Supervision.Waits != nil) || t.Phase == assistantwire.TaskPhaseDone)) {
		return
	}
	if !ok {
		closed, found := s.closedTaskOf(ctx, mid, sid)
		if !found {
			return
		}
		s.loadSendsOut(ctx) // the sends of more for it a manager before this one kept (tasks_sends_out.go)
		switch s.closedTurnReopens(closed, mid, sid) {
		case closedTurnHeld:
			s.logf("task %s: accepted; its agent works again while more for it is being sent: held for that send's answer", closed.ID)
			s.saveSendsOut(ctx) // the hold too: after a restart, the turn is the task's (recoverSendsOut)
			return
		case closedTurnStays:
			if s.shouldLogClosedTurn(closed, mid, sid, false) {
				s.logf(ignoredClosedStart, closed.ID)
			}
			return
		}
		if err := s.reopenTodo(ctx, closed.ID); err != nil {
			s.logf("task %s: reopen: %v", closed.ID, err)
			return
		}
		if closed.DoneBy == db.DoneByReview {
			s.sendsOpened(ctx, closed, mid, sid) // the send it was opened for is done with
		}
		if t, ok = s.taskOf(ctx, mid, sid); !ok {
			return
		}
		s.logf("task %s: reopened: its agent works again", t.ID)
	}
	s.cancelTaskSettleTimer(mid, sid)
	s.clearDoneProgress(ctx, t.ID)
	s.taskWorks(ctx, t, row.NativeLoop || row.GoalTurn, false, time.Time{})
}

// taskWorks begins the stretch on open task t, clearing prior judgment and wait state for new work. A nonzero
// recoveredEndAt preserves the automatic review after that turn. s.tasks.completionMu is held (taskWorking,
// or taskStartMissed for a start nobody heard).
func (s *Service) taskWorks(ctx context.Context, t Todo, nativeLoop, keepReportedWait bool, recoveredEndAt time.Time, reserved ...time.Time) {
	keepAuto := !recoveredEndAt.IsZero()
	if !keepAuto {
		mid, sid := codereview.TurnStartSourceFrom(ctx)
		if !todolist.StartTodoWork(ctx, s.store(), t.ID, mid, sid, s.canonical, func(e error) bool { return errors.Is(e, db.ErrTodoAgentNotLinked) }, s.logf) {
			return
		}
		_ = s.reopenTodo(ctx, t.ID) // #28527 a new turn leaves user_check; no-op otherwise
		// A new turn means the terminal/session may have been reopened: lift any terminal goal-sync
		// suppression so the next wait sync can probe the restored session instead of staying muted.
		s.ResetGoalsForNewTurn(ctx, t.Agents)
	}
	now := time.Now()
	s.tasks.mu.Lock()
	s.tasks.working[t.ID] = now
	if len(reserved) > 0 && !reserved[0].IsZero() && s.tasks.receipted[t.ID].Equal(reserved[0]) && reserved[0].Before(now) {
		s.tasks.receipted[t.ID] = now
	}
	s.tasks.mu.Unlock()
	s.tasks.turns.ClearUnconfirmed(ctx, t.ID, "")
	s.tasks.turns.DiscardJudgment(ctx, t.ID, time.Time{}, true)
	if err := s.tasks.turns.RecordCloseDecline(ctx, t.ID, time.Time{}, recoveredEndAt); err != nil {
		s.logf("task %s: clearing close decline: %v", t.ID, err)
	}
	if keepAuto {
		if !keepReportedWait && t.RuntimeAt.Before(recoveredEndAt) && (t.HasTaskRuntime() || t.RuntimeBlock != nil) {
			s.taskRuntimeWorking(ctx, t, now, recoveredEndAt, true)
		}
		return
	}
	var waitBefore time.Time
	if nativeLoop && (t.Supervision.StateOf(t) == todobook.ReviewParked || t.Phase == assistantwire.TaskPhaseWaiting && t.WaitState != nil) {
		if v := t.Supervision; v.StateOf(t) == todobook.ReviewRework && len(v.Reviews) > 0 && v.Reviews[len(v.Reviews)-1].Verdict == todobook.ReviewRework {
			waitBefore = v.Reviews[len(v.Reviews)-1].At
		}
		if !t.RuntimeAt.Before(waitBefore) {
			return
		}
	}
	if keepReportedWait {
		// A park created after this declaration belongs to the recovered turn.
		// Older parking/review state still ends, while the new declaration survives.
		if park := t.Supervision.Parking(); park == nil || park.At.Before(t.RuntimeAt) {
			s.clearTaskCheck(ctx, t.ID)
			if t.Supervision != nil {
				s.supervisedWorking(ctx, t)
			}
		}
		return
	}
	s.interruptsSoon() // an interrupted receipt of it reads resumed now (interruptions.go)
	s.cancelAgentWaitOnWork(ctx, t)
	if t.HasTaskRuntime() || t.RuntimeBlock != nil {
		s.taskRuntimeWorking(ctx, t, now, waitBefore, false)
	} else {
		s.clearTaskCheck(ctx, t.ID)
		s.setTaskStage(ctx, t.ID, "develop", "")
	}
	s.taskPlanApproval()
	if t.Supervision != nil {
		s.supervisedWorking(ctx, t)
	}
}

// sendReopens: what conversation self sends the agent of accepted task t asks t for more. self is t's conversation, its
// supervisor, or the background supervisor standing in for the main conversation (backgroundSupervises: it accepts and
// reworks the main conversation's tasks while their ledger keeps the main conversation as the supervisor), for a task
// whose signals go to it: one whose ledger names the main conversation or no one (digestTo). A task another
// conversation supervises sends that conversation its review signals, so the background supervisor's send leaves it
// closed. Any other conversation's send is its own business with the agent.
func (s *Service) sendReopens(ctx context.Context, self string, t Todo) bool {
	if self == "" {
		return false
	}
	if self == t.Origin || t.Supervision != nil && self == t.Supervision.Supervisor {
		return true
	}
	if !s.backgroundSupervises(ctx, self, t) {
		return false
	}
	sup := t.Supervision.Supervisor
	return sup == "" || sup == s.settings(ctx).Main
}

// closedTurn is what a new turn of its agent does to a closed task (closedTurnReopens).
type closedTurn int

const (
	closedTurnStays closedTurn = iota // other work: the task stays closed
	closedTurnOpens                   // the task opens again, and the turn is followed
	closedTurnHeld                    // a send that may reopen it is out: its answer decides (agentSendNote.sent)
)

const closedTurnLoggedCap = 512

type closedTurnLogKey struct {
	todoID  string
	doneAt  int64
	machine string
	session string
	ended   bool
}

func (s *Service) shouldLogClosedTurn(t Todo, mid, sid string, ended bool) bool {
	var doneAt int64
	if t.DoneAt != nil {
		doneAt = t.DoneAt.UnixNano()
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	return taskapp.ShouldLogClosedTurn(&s.tasks.closedTurnLogged, closedTurnLogKey{todoID: t.ID, doneAt: doneAt, machine: mid, session: sid, ended: ended}, closedTurnLoggedCap)
}

// closedTurnReopens: what a new turn of agent mid/sid does to closed task t (taskWorking). One the hub's judge closed
// on its own opens again: that close is provisional (nobody accepted it, the judge may have been early), and more for
// it comes as a turn of its agent (#5892). One its supervisor accepted (done_by review) is closed for good, whoever
// started its agent: a turn for the agent's own timers, other conversations, messages from other sessions or the
// owner's words in its own session is no word that the task wants more. Such turns reopened the finished task each
// time and woke its supervision again, "judged done, waiting for your review" (#6726 for adopted agents; #7539 for
// agents a task_plan started, which once reopened on any turn). An accepted task reopens only for what the task's
// conversation, its supervisor or the background supervisor acting for it (sendReopens) sent the agent after the
// acceptance: agent_send, agent_interrupt with then, or the owner's message on the task's card (which, when its agents
// have all stopped, reopens the task once its new agent started, routeToTaskAs). A send the node took reopens the task
// itself (agentSendNote.sent, tasks_sends_out.go). The agent's next turn after a send whose answer was unknown opens it
// here, however late (the agent may read the text much later); one that starts while a send is out is held for the
// answer. The owner can still reopen one by hand,
// and todo_reopen does too. That covers an acceptance by the judge's own spot check (supervise_sample.go), which is a
// review too.
func (s *Service) closedTurnReopens(t Todo, mid, sid string) closedTurn {
	if t.DoneBy != db.DoneByReview {
		return closedTurnOpens
	}
	if t.DoneAt == nil {
		return closedTurnStays
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	o := s.tasks.sendsOut[[2]string{mid, sid}]
	switch pending, answered := o.asking(t.ID, *t.DoneAt, time.Now()); {
	case answered: // it may be the turn that send asked for: no answer to wait for
		return closedTurnOpens
	case pending:
		o.held, o.heldAt, o.ended = t.ID, *t.DoneAt, false
		return closedTurnHeld
	}
	return closedTurnStays
}

type receiptBody struct {
	Title   string `json:"title"`
	State   string `json:"state"` // done, failed, interrupted
	Summary string `json:"summary,omitempty"`
	PR      string `json:"pr,omitempty"`
	Machine string `json:"machine,omitempty"`
	// RetryWith lists launchers the same computer can use after a failed start.
	RetryWith []string `json:"retry_with,omitempty"`
	// Files: what the agent handed over this turn (task_files.go, #10511): name and where it is on the conversation's
	// computer, or why it could not come. Clients that do not know it ignore it.
	Files  []taskFile     `json:"files,omitempty"`
	Review *receiptReview `json:"review,omitempty"`
	// MachineID and SessionID name the run whose turn this is (#10465), so a reader of the to-do's history can give the
	// receipt to that run instead of guessing from the computer's name. Absent where no run started (a failed start)
	// and on older receipts.
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	// Criteria: a done receipt's list of its brief's criteria as they stood when the agent stopped (#3822,
	// briefCriteriaNow): met or not met as the supervision ledger tracks them (#3635: the agent's reports and the
	// reviews), unchecked while pending there, or dropped by a scope change.
	// Absent without a brief or criteria. CriteriaMore: how many the list left out.
	Criteria     []briefs.BriefCriterion `json:"criteria,omitempty"`
	CriteriaMore int                     `json:"criteria_more,omitempty"`
	// Reroute names the machine a flexible task was moved off and where it landed, with the health-check reason;
	// absent when it ran where it was asked (#2271).
	Reroute *PlanReroute `json:"reroute,omitempty"`
	// Error: what the model service answered when the turn was cut off (interrupted), for the card's detail.
	Error string `json:"error,omitempty"`
	// Interrupted receipts only (interruptions.go): Cause is the kind of error, Group the receipt heading the batch this
	// one joined (empty on a head), Resolution how its task was dealt with since (worked out on every read), Batch the
	// batch on its head.
	Cause      string        `json:"cause,omitempty"`
	Group      string        `json:"group,omitempty"`
	Resolution string        `json:"resolution,omitempty"`
	Batch      *receiptBatch `json:"batch,omitempty"`
}

// rerouteOfTask resolves the recorded machine reroute for the plan task that runs todoID: nil when the task has no
// plan, the plan no longer holds it, or it was never moved (#2271).
func (s *Service) rerouteOfTask(ctx context.Context, todoID, planID string) *PlanReroute {
	if planID == "" {
		return nil
	}
	p, err := s.loadPlan(ctx, planID)
	if err != nil || p == nil {
		return nil
	}
	for i := range p.Tasks {
		if p.Tasks[i].TodoID == todoID {
			if decision := p.Tasks[i].Placement; decision != nil && decision.Reroute != nil {
				return decision.Reroute
			}
			return p.Tasks[i].Reroute
		}
	}
	return nil
}

type receiptReview struct {
	State    string `json:"state"` // checking: Persona follows up; awaiting: completion already judged
	Criteria int    `json:"criteria"`
}

// interruptedSummary is an interrupted task's receipt: the error itself is no conclusion (#1516).
const interruptedSummary = assistantwire.InterruptedSummary

var quietTurnKind = taskapp.QuietTurnKind

// silentTurnErrorIn is the interrupted receipt's detail for a turn with no output at all (turnread.Silent, #2349), in l.
// Not kept in a package variable: that would read the catalogs whenever personad starts, a hook too (#1308).
func silentTurnErrorIn(l i18n.Lang) string { return i18n.T(l, "assistant-tasks.silent_turn") }

var prLink = linkroles.PRLink

// taskTurnEnded: one of the task's agents (sid on machine) ended a turn. Once none of them works or waits for the
// user any more, the conversation gets a receipt (once per stretch of work), and the judge records delivery for review.
func (s *Service) taskTurnEnded(ctx context.Context, machine, sid string) {
	_, _ = s.taskTurnEndedOutcome(ctx, machine, sid)
}

// taskSettleDelay returns how long to wait before settling machine/sid's ended task turn.
// Ordinary turns always wait the full settleDelay (DoneDelayMS). Only an active bound agent of an
// open supervised task with a valid current-round report_to_supervisor(done) and clean stopped state
// uses the shortened fastDoneSettleDelay window (never longer than settleDelay).
func (s *Service) taskSettleDelay(ctx context.Context, machine, sid string) time.Duration {
	base := s.settleDelay(ctx)
	if base <= 0 {
		return 0
	}
	if s.canFastSettleDoneReport(ctx, machine, sid, time.Now()) {
		return min(base, fastDoneSettleDelay)
	}
	return base
}

// canFastSettleDoneReport reports whether machine/sid satisfies every fail-closed prerequisite to
// shorten DoneDelayMS after an explicit report_to_supervisor(done):
//   - active (unreleased, undismissed) bound agent on an open, non-cancelled, supervised task;
//   - not a spawned subagent while a primary agent is still active (#20686);
//   - live, current-round upReportDone from this exact agent (not cleared by a new turn, not
//     predating task creation, supervision updates, reopen, or the current work stretch, not
//     already receipted for the stretch, and not parked in structured TaskPhaseWaiting);
//   - stopped, non-starting session with no pending interactions, no queued/undelivered input,
//     no pending switch/effort/mode restart, no turn error or rate-limit/usage-limit continuation,
//     and no alive background work (shells, subagents, workflows, or monitors);
//   - all current active sibling agents on the same task reachable and settled.
func (s *Service) canFastSettleDoneReport(ctx context.Context, machine, sid string, now time.Time) bool {
	if machine == "" || sid == "" {
		return false
	}
	canon := s.canonical(machine)
	if s.meetingHooks().TurnNow(canon, sid) {
		return false
	}
	t, ok := s.taskOf(ctx, canon, sid)
	if !ok || t.DoneAt != nil || t.Cancelled() || t.AgentAborted(canon, sid) {
		return false
	}
	if t.Supervision == nil || t.Supervision.Supervisor == "" ||
		t.Supervision.Progress == nil || t.Supervision.Progress.Kind != upReportDone {
		return false
	}
	if s.isSpawnedSubagentWithActivePrimary(t, canon, sid) {
		return false
	}
	activeLinked := false
	for _, a := range t.Agents {
		if a.MachineID == canon && a.SessionID == sid && a.ReleasedAt == nil && a.DismissedAt == nil {
			activeLinked = true
			break
		}
	}
	if !activeLinked {
		return false
	}
	s.tasks.mu.Lock()
	held := s.tasks.sendsOut[[2]string{canon, sid}]
	holding := held != nil && held.held != ""
	since := s.tasks.working[t.ID]
	receipted := s.tasks.receipted[t.ID]
	s.tasks.mu.Unlock()
	if holding {
		return false
	}
	if !receipted.IsZero() && !receipted.Before(since) {
		return false
	}

	list, err := s.sessions(ctx, canon)
	if err != nil {
		return false
	}
	c, ok := findListedSession(list, sid)
	if !ok {
		return false
	}
	if c.MachineID == "" {
		c.MachineID = canon
	}
	reportAt, reported := todobook.TaskReportedDone(t, c)
	if !reported {
		return false
	}
	if !t.CreatedAt.IsZero() && reportAt.Before(t.CreatedAt) {
		return false
	}
	if !since.IsZero() && reportAt.Before(since) {
		return false
	}
	if !s.sessionReadyForFastDoneSettle(c, reportAt, now) {
		return false
	}

	lists := machineSessions{canon: {list: list}}
	rawAgents := s.withPersonWait(s.taskAgentsIn(ctx, t, lists))
	for m, l := range lists {
		if l.err != nil || !s.machineFresh(m) {
			return false
		}
	}
	gone := todobook.SupersededAgents(t, rawAgents)
	agents := s.proveStoppedAgents(ctx, t, todobook.CurrentTaskAgents(rawAgents, gone))
	if !s.taskAgentsSettledCurrent(t, agents, gone) {
		return false
	}
	for _, a := range agents {
		if a.Starting || len(a.Queued) > 0 || a.QueuedRelayed > 0 || s.queuedFor(a.SessionID) > 0 ||
			logicalrow.HasPendingInput(&a) ||
			limitwait.LimitTakenUp(a, now) || models.TransientRateLimited(a) {
			return false
		}
	}
	return true
}

func (s *Service) sessionReadyForFastDoneSettle(c proto.Session, reportAt, now time.Time) bool {
	text, _ := fleetstate.TurnError(c)
	return taskapp.FastDoneSessionReady(c, now, logicalrow.HasPendingInput(&c), s.queuedFor(c.SessionID) > 0,
		text != "", models.TransientRateLimited(c), limitwait.LimitTakenUp(c, now)) &&
		todobook.TaskAgentSettledReported(c, true, reportAt, false)
}

// scheduleTaskTurnSettle arms (or replaces) the per-session timer that settles machine/sid's ended
// task turn, using fastDoneSettleDelay when an explicit valid done report is already present.
func (s *Service) scheduleTaskTurnSettle(ctx context.Context, machine, sid string) {
	canon := s.canonical(machine)
	ref := SessionRef{MachineID: canon, SessionID: sid}
	now := time.Now()
	delay := max(s.taskSettleDelay(ctx, canon, sid), 0)
	s.armTaskSettleTimer(ctx, ref, now, now.Add(delay), delay)
}

func (s *Service) armTaskSettleTimer(ctx context.Context, ref SessionRef, endedAt, fireAt time.Time, delay time.Duration) {
	s.tasks.settle.Arm(ctx, ref, endedAt, fireAt, delay, s.runCtx, func(runCtx context.Context, r SessionRef) {
		s.taskTurnSettled(runCtx, r.MachineID, r.SessionID)
	})
}

// acceleratePendingTaskSettle shortens an already-armed task-settle timer for machine/sid when a
// valid report_to_supervisor(done) arrives after TurnEnded within the DoneDelayMS window. It never
// creates a settle timer when no TurnEnded timer is pending.
func (s *Service) acceleratePendingTaskSettle(ctx context.Context, machine, sid string) {
	if machine == "" || sid == "" {
		return
	}
	canon := s.canonical(machine)
	ref := SessionRef{MachineID: canon, SessionID: sid}
	curSeq, endedAt, fireAt, ok := s.tasks.settle.Lookup(ref)
	if !ok {
		return
	}
	base := s.settleDelay(ctx)
	fastDelay := max(min(base, fastDoneSettleDelay), 0)
	targetAt := endedAt.Add(fastDelay)
	if !targetAt.Before(fireAt) {
		return
	}
	now := time.Now()
	if !s.canFastSettleDoneReport(ctx, canon, sid, now) {
		return
	}
	remaining := max(targetAt.Sub(now), 0)
	s.tasks.settle.ReplaceEarlier(context.WithoutCancel(ctx), ref, curSeq, endedAt, now.Add(remaining), remaining, s.runCtx, func(runCtx context.Context, r SessionRef) {
		s.taskTurnSettled(runCtx, r.MachineID, r.SessionID)
	})
}

func (s *Service) cancelTaskSettleTimer(machine, sid string) {
	if machine == "" || sid == "" {
		return
	}
	s.tasks.settle.Cancel(SessionRef{MachineID: s.canonical(machine), SessionID: sid})
}

// stopTaskSettleTimers stops the settle timers for good and ends the contexts of those firing, waiting for none.
func (s *Service) stopTaskSettleTimers() { s.tasks.settle.Disarm() }

// taskTurnEndedOutcome preserves whether this particular settlement could not reach an agent. A later probe is not a
// substitute: a transient failure may already have recovered by then, losing the reason to retain the recheck.
func (s *Service) taskTurnEndedOutcome(ctx context.Context, machine, sid string) (turnSettle, bool) {
	if delay := s.taskSettleDelay(ctx, machine, sid); delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return settleLater, false
		case <-timer.C:
		}
	}
	var unreachable bool
	result := s.settleTurnReporting(ctx, machine, sid, "", &unreachable)
	return result, unreachable
}

// taskTurnSettled is taskTurnEnded once the turn stayed still: after its sleep, or scheduleTaskTurnSettle's timer.
func (s *Service) taskTurnSettled(ctx context.Context, machine, sid string) {
	s.settleTurn(ctx, machine, sid, "")
}

// turnSettle is what settleTurn made of a turn's end.
type turnSettle int

const (
	// settleRefused: nothing is made of this end as the task stands: no task (or another one's agent), a cancelled
	// one, an agent let go, a meeting's turn. Looking at it again changes nothing.
	settleRefused turnSettle = iota
	// settleLater: not now. An agent works or waits, a usage limit is waited out, the node did not answer, another
	// look is at it, or the task changed under this one.
	settleLater
	// settleHeld: the turn stopped between its tools and its answer (the user stopped it there): no receipt until
	// something is written to its transcript.
	settleHeld
	// settleTaken: the turn has its receipt, from this look or one before it.
	settleTaken
)

// settleTurn is taskTurnSettled, and says what it made of the end. unheard: the todo for which the supervision sweep
// read this turn closed in the session's transcript, with the ledger not having it (recoverTurn, task_turns.go); ""
// for an end that was told. A start nobody heard is taken here then (taskStartMissed), and only once every look that
// can refuse or put off the end has passed and the transcript, read again, still shows the turn closed: an end that
// is not taken leaves the task as it was (its stage, its check, what its supervisor waits for).
func (s *Service) settleTurn(ctx context.Context, machine, sid, unheard string) turnSettle {
	return s.settleTurnReporting(ctx, machine, sid, unheard, nil)
}

func taskReportedDoneProgress(t Todo) bool {
	return t.Supervision != nil && t.Supervision.Progress != nil && t.Supervision.Progress.Kind == upReportDone
}

// settleTurnReporting additionally reports an unreachable agent read, the one settleLater reason that has no other
// wake guaranteed. Existing callers keep the turnSettle-only wrapper above. Whoever calls it (a settle timer, a
// goroutine of a turn's end), it is task supervision's from its first read on: refused once stopped for good, and
// counted with a context the stop ends before it asks a node or writes anything (stopTasks).
func (s *Service) settleTurnReporting(ctx context.Context, machine, sid, unheard string, unreachable *bool) turnSettle {
	ctx, left, ok := s.tasks.judging.Track(ctx, "")
	if !ok {
		return settleLater
	}
	defer left()
	if s.meetingHooks().TurnNow(machine, sid) {
		return settleRefused // a meeting's batch: never the task's progress, report or completion (meeting_turns.go)
	}
	if s.endHeld(ctx, machine, sid) {
		s.logf("agent %s/%s ended a turn held for a send still out: taken up once that send is answered", machine, short(sid))
		return settleLater
	}
	t, ok := s.taskOf(ctx, machine, sid)
	if !ok {
		// A session opened manually on the Agents page is not adopted just because its turn did work (#5732).
		if closed, found := s.closedTaskOf(ctx, machine, sid); found {
			// Its closed task's agent still: a turn nobody sent for the task, or one running when it was accepted
			// (#7539). Nothing is made of its end; log once per close cycle so reused long-lived sessions do not
			// spam logs on every subsequent unrelated turn (#16421).
			if s.shouldLogClosedTurn(closed, machine, sid, true) {
				s.logf(droppedClosedEnd, closed.ID, machine, short(sid))
			}
		} else if unheard == "" {
			if open, found := s.todos.activeTodo([2]string{machine, sid}); found && open.Origin == "" && taskReportedDoneProgress(open) {
				s.logf("task %s: settle skipped for %s/%s: origin empty", open.ID, machine, short(sid))
			}
		}
		return settleRefused
	}
	if unheard != "" && t.ID != unheard {
		return settleRefused // the session is another task's agent now: its turns are not this todo's
	}
	if current, ok := s.todoNow(t.ID); ok && (current.Cancelled() || current.AgentAborted(machine, sid)) {
		s.logf("task %s: cancelled or agent %s/%s aborted: skipping turn end", t.ID, machine, sid)
		return settleRefused
	}
	rawAgents, reached := s.taskAgentsReached(ctx, t)
	curRaw, agents, proofs, gone, reached := settledRoundAgents(ctx, s, t, rawAgents, reached)
	provenStopped := map[[2]string]bool{}
	for _, c := range curRaw {
		if taskapp.ProvenStoppedRow(c) {
			provenStopped[[2]string{c.MachineID, c.SessionID}] = true
		}
	}
	roundbind.ProofsTaken(t.ID) // the representative below comes from these proofs, whatever is on record by then
	var inboxRecipient proto.Session
	if s.tasks.turns.InboxRecipient(ctx, t.ID, machine, sid) {
		for _, c := range agents {
			if c.MachineID == machine && c.SessionID == sid {
				inboxRecipient = c
				break
			}
		}
	}
	if !reached || !s.taskAgentsSettledCurrent(t, agents, gone) {
		if unreachable != nil {
			*unreachable = !reached
		}
		// An event belongs to one Agent's turn, not the aggregate task's completion.
		if s.queuedFor(inboxRecipient.SessionID) == 0 && taskAgentSettled(inboxRecipient) && !limitwait.LimitTakenUp(inboxRecipient, time.Now()) {
			items, read := s.lastTurnItems(ctx, machine, sid)
			if _, closed := turnEndOf(items); read && closed &&
				s.taskInboxTurnEnded(ctx, t, inboxRecipient, items, turnread.Silent(items)) {
				return settleTaken
			}
		}
		if unheard == "" && taskReportedDoneProgress(t) {
			s.logf("task %s: settle deferred for %s/%s: reached=%t agents=%d", t.ID, machine, short(sid), reached, len(agents))
		}
		return settleLater
	}
	var last, cut proto.Session
	for _, c := range agents {
		if !s.taskAgentSettledIn(t, agents, c) { // as taskAgentsSettled read it: a done report's left-over shells do not hold it
			return settleLater
		}
		if !c.Assistant && models.TransientRateLimited(c) {
			// Use the manager's current decision before the next fleet publish.
			// An early task timer must not settle a retryable 429 as interrupted.
			if e, ok := s.workEntry([2]string{c.MachineID, c.SessionID}); ok && sameTurn(c, e.TurnAt) {
				c.Work = &e.Work
			} else if c.ReadOnlyReason == "" && !c.HiddenByDirectory() && c.PendingInteractions == 0 &&
				s.triageSwitches(ctx).transientOn() {
				return settleLater
			}
		}
		if w := c.Work; w != nil && w.Phase == proto.WorkBlocked && w.On == proto.WaitTransient && !w.WakeAt.IsZero() {
			return settleLater // "Continue" goes by itself (agents_work.go): the receipt waits for how that ends
		}
		if !c.Assistant && s.workTurn1FailoverPending(ctx, t, c) {
			return settleLater // Turn-1 zero-progress 503/529 auto-failover is pending or in flight
		}
		if now := time.Now(); limitwait.LimitTakenUp(c, now) && now.Before(limitwait.LimitLookAgain(c, now)) {
			// A usage limit stopped it until the reset, and its CLI or the manager goes on then (limitwait): the
			// receipt waits for how that ends. Looked at again once the wait is over, so a turn that did not go on after
			// all (the continue cancelled) still gets its receipt.
			s.taskTurnEndedAfter(ctx, machine, sid, limitwait.LimitLookAgain(c, now))
			return settleLater
		}
		// The node's word, whatever the state now; or, once it stopped, Claude Code's last words when they are the
		// error ("API Error: …", "Not logged in · …"): the node's raw list has no turn error for those (fleet.go
		// turnError reads them for the apps).
		text, kind := strings.TrimSpace(c.TurnError), c.TurnErrorKind
		if text == "" {
			text, kind = fleetstate.TurnError(c)
		}
		if proto.SilentTurnKind(kind) {
			text = "" // the hub's own word on a turn with no output, from a look before (task/quiet): its items say it again
		}
		if (text != "" || models.TransientRateLimited(c)) && (cut.SessionID == "" || c.UpdatedAt.After(cut.UpdatedAt)) {
			cut = c
			cut.TurnError, cut.TurnErrorKind = text, kind
		}
	}
	if last, _ = roundbind.SelectRankedSession(agents, proofs.Rank); inboxRecipient.SessionID != "" {
		last = inboxRecipient // another Agent's newer timestamp cannot choose this event's transcript
	}
	var items []proto.Item
	read, held := false, false
	missedStart := false
	if unheard != "" {
		// Nothing above refuses the end. The turn must still be closed where the node has it now (the sweep's read is
		// a moment old), no other look may be at it, and it must be one that gets a receipt, before a start nobody
		// heard is taken for it.
		heard, settling := s.turnStartHeard(t.ID)
		if settling {
			return settleLater
		}
		if items, read = s.lastTurnItems(ctx, last.MachineID, last.SessionID); !read {
			return settleLater
		}
		// A turn from before the round yields to an interruption within it (#42817), before any look at the end.
		if last, items, read, held = roundbind.EarlierTurnYields(agents, &proofs, last, items, read, inboxRecipient.SessionID != "", s.tasks.turns.ProofEpoch, s.tasks.turns.NoteProof,
			s.roundPeerItems(ctx, t.ID)); held {
			return settleLater
		}
		if _, closed := turnEndForSession(last, items); !closed {
			return settleLater // it went on since the sweep read it
		}
		_, stopped := s.tasks.quiet.StopFor(last.MachineID, last.SessionID, s.taskStretch(t))
		if cut.SessionID == "" && !(taskapp.DistinctSessionCount(agents) > 1 && taskapp.TurnEndInterrupted(items)) && taskapp.TaskTurnAwaitingAnswer(items) && quietTurnKind(items, stopped) == "" {
			return settleHeld // stopped between its tools and its answer: held as below, with no start taken for it
		}
		if res := s.unheardPeersSettled(ctx, agents, provenStopped, last); res != settleTaken {
			return res
		}
		if taskapp.TurnEndInterrupted(items) && (taskapp.IsLateNativeAbortAfterTurnEnd(items) || !heard && s.taskHasNoOpenRound(t.ID)) {
			return settleRefused // a late native abort never reopens the task, nor ends a heard start whose prompt is not in yet
		}
		if !heard {
			s.logf("task %s: its agent %s/%s ended a turn with no start heard: taken up", t.ID, last.MachineID, short(last.SessionID))
			missedStart = true
		}
	} else if uKey, hasUnconf := s.tasks.turns.Unconfirmed(ctx, t.ID); hasUnconf {
		_, settling := s.turnStartHeard(t.ID)
		res, got, ok := roundbind.SettleUnconfirmedEnd(uKey, settling, last.Status == proto.StatusDone || strings.TrimSpace(last.LastText) != "", func() (string, bool, bool, bool, bool, bool, bool, []proto.Item) {
			return readUnconfirmedTurn(ctx, s, t.ID, last)
		}, func() { s.tasks.turns.ClearUnconfirmed(ctx, t.ID, "") })
		if items, read = got, ok; res != roundbind.UnconfirmedMissedStart {
			return turnSettle(res)
		}
		missedStart = true
	}
	s.tasks.mu.Lock()
	since, worked := s.tasks.working[t.ID]
	if !worked {
		since = t.CreatedAt // a hub restarted since it began: count from the start
	}
	if r, ok := s.tasks.receipted[t.ID]; ok && !r.Before(since) && !missedStart || missedStart && s.tasks.judging.Has(t.ID) {
		s.tasks.mu.Unlock()
		return settleLater // this stretch has its receipt, or another look is writing it
	}
	// With the reservation, under the task lock: no look sees the one without the other (turnStartHeard), and the
	// sweep leaves this turn alone while its end is handled here. The mark is in memory: nothing here waits for the
	// ledger, whose mutex is held across its database writes (turns.Ledger's lock order). Stopped for
	// good, nothing is reserved or written: the next service settles the turn (stopTasks).
	ctx, leave, judged := s.tasks.judging.Track(ctx, t.ID)
	if !judged {
		s.tasks.mu.Unlock()
		return settleLater
	}
	defer leave()
	reserved := time.Now()
	s.tasks.receipted[t.ID] = reserved
	s.tasks.mu.Unlock()
	// Reserve first: resumed-work idle retraction may wait on the turn ledger, and a look must be able to observe this
	// receipt while that ledger is held. The task's other work still happens before its receipt is written.
	if missedStart {
		started, next, ok := startMissedTurn(ctx, s, t.ID, last.Loop != nil || last.GoalTurn() || schedulewatch.NativeLoopStart(items).NativeLoopID != "", items, last, reserved)
		if !ok {
			s.releaseReceiptOnly(t.ID, reserved)
			return settleRefused
		}
		t = next
		s.tasks.mu.Lock()
		if since, worked = s.tasks.working[t.ID]; reserved.Before(started) && s.tasks.receipted[t.ID].Equal(started) {
			reserved = started
		}
		s.tasks.mu.Unlock()
	}
	cctx, cancel := s.tasks.judging.Detach(ctx, 30*time.Second)
	defer cancel()
	if !s.taskWorkCurrent(t.ID, since) || !s.taskRuntimeSettled(cctx, t) {
		s.releaseReceipt(ctx, t.ID, machine, sid, reserved)
		return settleLater
	}
	if unheard == "" {
		if !read {
			// The turn as its transcript has it: read before any receipt, since its end names the turn (task_turns.go).
			items, read = s.lastTurnItems(cctx, last.MachineID, last.SessionID)
		}
		if !s.taskWorkCurrent(t.ID, since) || !s.taskRuntimeSettled(cctx, t) {
			s.releaseReceipt(ctx, t.ID, machine, sid, reserved)
			return settleLater
		}
	}
	if last, items, read, held = roundbind.SelectRoundTurn(agents, &proofs, last, items, read, inboxRecipient.SessionID != "", roundbind.TurnEvent(machine, sid, unheard), provenStopped, s.tasks.turns.ProofEpoch, s.tasks.turns.NoteProof,
		s.roundPeerItems(cctx, t.ID),
		func(c proto.Session, its []proto.Item) string { e, _ := turnEndForSession(c, its); return e.Key }); held {
		s.releaseReceipt(ctx, t.ID, machine, sid, reserved)
		return settleLater
	}
	// The computer named is the one of the run the receipt names (#10465), not of the session whose end set this off,
	// and it is read once the round's turn is chosen (SelectRoundTurn): either may be on another of two computers.
	run := last
	if cut.SessionID != "" {
		run = cut
	}
	name := cmp.Or(run.MachineID, machine)
	if m, ok := s.device(cctx, name); ok {
		name = m.Name
	}
	end, named := turnEndForSession(last, items)
	nativeInterrupted := read && taskapp.TurnEndInterrupted(items)
	if unheard == "" && cut.SessionID == "" && (len(provenStopped) > 0 || last.SessionID != sid) && taskapp.RequiresNativeTurnEnd(last) {
		if !read {
			s.releaseReceipt(ctx, t.ID, machine, sid, reserved)
			return settleLater
		}
		if !named {
			gen, conn := s.tasks.turns.ProofEpoch(last.MachineID)
			s.tasks.turns.NoteOpen(last, conn, gen, s.taskActivityNow)
			s.releaseReceiptOnly(t.ID, reserved)
			return settleLater
		}
	}
	quiet := "" // the turn had no output: proto.TurnErrorNoOutput, or proto.TurnErrorStopped (task/quiet)
	// The Stop that interrupted this turn, if one did: read once, it classifies the turn and is the one its receipt
	// spends, never a newer one (stopFor, forgetStop).
	stop, stopped := s.tasks.quiet.StopFor(last.MachineID, last.SessionID, since)
	if read {
		quiet = quietTurnKind(items, stopped)
	}
	reconcileBudget := func() {
		if read {
			budgetRuntime(s).ReconcileTranscript(cctx, t.ID, t.Origin, last.MachineID, last.SessionID, items)
		}
	}
	coverPeers := inboxRecipient.SessionID == "" && !s.tasks.turns.InboxRecipient(cctx, t.ID, last.MachineID, last.SessionID)
	if cut.SessionID != "" {
		if !stop.IsZero() {
			s.tasks.quiet.ForgetAttempt(last.MachineID, last.SessionID, stop)
		}
		if _, again := s.tasks.turns.Take(cctx, t.ID, t.ReopenedAt, last, items, end, named, since, turns.Interrupted, "", "", func(e turns.TurnClose, st string) { s.projectReviewTurn(cctx, t, last, e, st) }, proofs.InterruptedEnds(last, named, end.Key, coverPeers && !(cut.Work != nil && stoppedOnTransientRateLimit(cut, *cut.Work) && t.Supervision != nil && hasOtherTaskAgent(t, cut.MachineID, cut.SessionID)))...); again {
			if read && turnread.Silent(items) {
				s.taskInboxTurnEnded(cctx, t, last, items, true)
			}
			return settleTaken // this very turn was taken up before: no second receipt
		}
		reconcileBudget()
		// A turn cut off by the model service is no end of the work: an interrupted receipt (with "Continue" on the card),
		// and nothing to judge or close (#1516).
		s.logf("task %s: interrupted: %s", t.ID, clip(oneLine(cut.TurnError), 200))
		where := [2]string{cut.MachineID, cut.SessionID}
		body := receiptBody{Title: t.Title, State: "interrupted", Summary: i18n.T(s.lang(cctx), "assistant-tasks.interrupted"), Machine: name,
			Error: clip(strings.TrimSpace(cut.TurnError), 300)}
		providerFailure := t.Supervision != nil && models.LauncherTurnFailed(cut)
		launcherRecovery := cut.Work != nil && stoppedOnTransientRateLimit(cut, *cut.Work)
		if models.TransientRateLimited(cut) {
			body.Cause = causeRateLimited
		}
		if launcherRecovery {
			body.Summary = rateLimitRecoveryText(s.lang(cctx))
		}
		if providerFailure {
			body.Summary = i18n.T(s.lang(cctx), "assistant-tasks.supervised_launcher_failure")
		}
		s.appendInterrupted(cctx, t, SessionRef{MachineID: cut.MachineID, SessionID: cut.SessionID}, body, false)
		s.tasks.turns.AcknowledgeReceipt(cctx, t.ID)
		if s.closedWhileRead(t.ID) {
			return settleTaken
		}
		s.observeTaskSoftFail(cctx, t, cut, taskapp.SameSessionItems(s.canonical(cut.MachineID), cut.SessionID, s.canonical(last.MachineID), last.SessionID, items), true, true)
		if read && s.taskInboxTurnEnded(cctx, t, last, items, turnread.Silent(items)) && turnread.Silent(items) {
			return settleTaken
		}
		if !launcherRecovery || t.Supervision == nil || !hasOtherTaskAgent(t, cut.MachineID, cut.SessionID) {
			if providerFailure {
				body.Summary += " " + workT(s.lang(cctx), "rate_limit_recovery")
			}
			s.taskInterruptedNotice(cctx, t, where, body, launcherRecovery || providerFailure)
		}
		if !providerFailure {
			s.taskReport(t, reports.Interrupted, name, where, body.Error, nil)
		}
		return settleTaken
	}
	if nativeInterrupted && quiet != proto.TurnErrorStopped {
		if unheard == "" && (taskapp.IsLateNativeAbortAfterTurnEnd(items) || !worked && s.taskHasNoOpenRound(t.ID)) {
			s.releaseReceiptOnly(t.ID, reserved)
			return settleRefused
		}
		if !stop.IsZero() {
			s.tasks.quiet.ForgetAttempt(last.MachineID, last.SessionID, stop)
		}
		e, again := s.tasks.turns.Take(cctx, t.ID, t.ReopenedAt, last, items, end, named, since, turns.Interrupted, "", "", func(e turns.TurnClose, st string) { s.projectReviewTurn(cctx, t, last, e, st) }, proofs.InterruptedEnds(last, named, end.Key, coverPeers)...)
		if again && (e.Receipt || e.Signal != nil) {
			if read && turnread.Silent(items) {
				s.taskInboxTurnEnded(cctx, t, last, items, true)
			}
			return settleTaken
		}
		if !again {
			reconcileBudget()
		}
		s.emitNativeInterruptedTurn(cctx, t, last, name, items, read)
		return settleTaken
	}
	if read && taskapp.TaskTurnAwaitingAnswer(items) && quiet == "" {
		if unheard == "" && taskReportedDoneProgress(t) {
			s.logf("task %s: settle deferred for %s/%s: awaiting answer", t.ID, machine, short(sid))
		}
		// Do not consume this stretch's receipt while the runtime is between tools and its answer.
		s.tasks.mu.Lock()
		if !s.tasks.working[t.ID].After(since) {
			delete(s.tasks.receipted, t.ID)
			if s.tasks.awaitingAnswer == nil {
				s.tasks.awaitingAnswer = make(map[SessionRef]bool)
			}
			s.tasks.awaitingAnswer[SessionRef{MachineID: machine, SessionID: sid}] = true
		}
		s.tasks.mu.Unlock()
		// The answer's update may have arrived during the transcript read, before
		// the retry was registered. Reconcile that update instead of waiting for another tick.
		if latest, ok := s.session(cctx, last.MachineID, last.SessionID); ok &&
			(latest.Status != last.Status || latest.Rev != last.Rev || latest.LastText != last.LastText || !latest.UpdatedAt.Equal(last.UpdatedAt)) &&
			s.takeTaskAnswerRetry(machine, sid) {
			s.scheduleTaskTurnSettle(context.WithoutCancel(ctx), machine, sid)
		}
		return settleLater
	}
	if quiet != "" {
		// The verdict is the turn's that was read: the row must not have moved while its transcript was (the row was
		// taken before the read). Moved, it is looked at again, the row and the transcript read together.
		now, presence, _ := s.sessionState(cctx, last.MachineID, last.SessionID)
		if presence != sessionPresencePresent || !turnread.SameRow(now, last) {
			s.releaseReceipt(ctx, t.ID, machine, sid, reserved)
			if presence == sessionPresenceMissing && quiet == proto.TurnErrorNoOutput {
				// Only a confirmed-missing recipient owes its recorded source a failure notice.
				s.taskInboxTurnEnded(cctx, t, last, items, true)
			}
			return settleLater
		}
		if !stop.IsZero() {
			s.tasks.quiet.ForgetAttempt(last.MachineID, last.SessionID, stop)
		}
		// The ledger keeps the verdict with the turn, for a manager started again (task/quiet).
		if e, again := s.tasks.turns.Take(cctx, t.ID, t.ReopenedAt, last, items, end, named, since, turns.Interrupted, quiet, "", func(e turns.TurnClose, st string) { s.projectReviewTurn(cctx, t, last, e, st) }, proofs.InterruptedEnds(last, named, end.Key, coverPeers && quiet != proto.TurnErrorStopped)...); again {
			// This very turn was taken up before: no second receipt. Its verdict is on the row all the same, where the
			// ledger has it (just put there for a turn taken without it) and the row does not show it yet.
			if m, ok := s.tasks.quiet.ForMachine(last.MachineID)[last.SessionID]; e.Silent != "" && (!ok || !m.Holds(last)) {
				s.tasks.quiet.MarkTurn(last, e.Silent, s.publishSessions)
			}
			// An external event's no-output turn still has to be reconciled with its retry ledger (#10050);
			// a turn Persona's Stop interrupted neither acknowledges nor retries its event.
			if e.Silent == proto.TurnErrorNoOutput {
				s.taskInboxTurnEnded(cctx, t, last, items, true)
			}
			return settleTaken
		}
		reconcileBudget()
		// The Agent's row says so too, not "done" (#10187).
		s.tasks.quiet.MarkTurn(last, quiet, s.publishSessions)
		l := s.lang(cctx)
		if quiet == proto.TurnErrorStopped {
			// The owner stopped the conversation that handed the task out, and Persona's Stop interrupted the Agent before
			// it had any output (stopReporting): stopped, not failed. A receipt that says so, with "Continue" on its card;
			// no notice or report, which that conversation does not get until the owner talks in it again.
			s.logf("task %s: stopped with its conversation before the turn had any output", t.ID)
			body := receiptBody{Title: t.Title, State: "interrupted", Summary: i18n.T(l, "assistant-tasks.stopped"), Machine: name,
				Error: quietbook.TurnText(l, quiet, silentTurnErrorIn), Cause: causeStopped}
			s.appendInterrupted(cctx, t, SessionRef{MachineID: last.MachineID, SessionID: last.SessionID}, body, true)
			s.tasks.turns.AcknowledgeReceipt(cctx, t.ID)
			return settleTaken
		}
		// No reply and no tool call, yet no error either (the model service answered 200 with nothing in it): no end
		// of the work. Interrupted, as a cut-off turn is, with nothing to judge or close (#2349).
		s.logf("task %s: interrupted: the turn had no output", t.ID)
		where := [2]string{last.MachineID, last.SessionID}
		body := receiptBody{Title: t.Title, State: "interrupted", Summary: i18n.T(l, "assistant-tasks.interrupted"), Machine: name,
			Error: silentTurnErrorIn(l)}
		s.appendInterrupted(cctx, t, SessionRef{MachineID: last.MachineID, SessionID: last.SessionID}, body, true)
		s.tasks.turns.AcknowledgeReceipt(cctx, t.ID)
		if s.closedWhileRead(t.ID) {
			return settleTaken
		}
		if s.taskInboxTurnEnded(cctx, t, last, items, true) {
			return settleTaken
		}
		s.taskInterruptedNotice(cctx, t, where, body, false)
		s.taskReport(t, reports.Interrupted, name, where, body.Error, nil)
		return settleTaken
	}
	if read {
		s.taskInboxTurnEnded(cctx, t, last, items, false)
	}
	// The whole last reply, as Markdown: the session list's last_text is one line cut at 200 characters.
	_, answer := turnread.Exchange(items)
	replyAt := cmp.Or(turnread.ReplyItem(items).TS, last.SaidAt())
	text := answer
	if text == "" && !isUnlinkedAgyPane(last, items) {
		text = strings.TrimSpace(last.LastText)
	}
	// A paged reply may have lost its tail (the file lines and the closeout are there): read the whole item.
	text = s.taskAnswer(cctx, last.MachineID, last.SessionID, items, text)
	current, ok := s.todoNow(t.ID)
	if !ok || current.Cancelled() || current.AgentAborted(machine, sid) || missedStart && named && t.Supervision != nil && current.Supervision != nil && !roundbind.SameReviewTimes(current.Supervision.Reviews, t.Supervision.Reviews, func(r TaskReview) time.Time { return r.At }) {
		s.logf("task %s: cancelled, reviewed, or agent %s/%s aborted: not issuing done receipt", t.ID, machine, sid)
		return settleRefused
	}
	fire := schedulewatch.NativeLoopStart(items)
	if evidence := nativeLoopNoopEvidence(current, fire, text); current.DoneAt == nil && named && !stopped && evidence != "" {
		if _, again := s.tasks.turns.Take(cctx, t.ID, t.ReopenedAt, last, items, end, true, since, turns.LoopNoop, "", evidence, func(e turns.TurnClose, st string) { s.projectReviewTurn(cctx, t, last, e, st) }); !again {
			reconcileBudget()
		}
		s.signalNativeLoopNoop(cctx, t)
		return settleTaken
	}
	if read && named && !stopped && placeholderTurn(current, last, items, text) {
		switch s.placeholderTurnEnded(cctx, current, last, items, end, since) {
		case placeholderTaken:
			// Only a placeholder while the work is open: no answer to judge, resumed or handed to its supervisor (#18675).
			if !stop.IsZero() {
				s.tasks.quiet.ForgetAttempt(last.MachineID, last.SessionID, stop)
			}
			return settleTaken
		case placeholderDefer:
			s.releaseReceipt(ctx, t.ID, machine, sid, reserved)
			return settleLater
		}
	}
	if read && text != "" && !stopped && !turnread.Quiet(items) && current.Supervision.StateOf(current) == todobook.ReviewParked &&
		(last.Loop != nil || fire.NativeLoopID != "") && !last.GoalTurn() {
		s.finishNativeLoopPark(cctx, current, cmp.Or(fire.TS, since))
	}
	if !stop.IsZero() {
		s.tasks.quiet.ForgetAttempt(last.MachineID, last.SessionID, stop)
	} // a Stop that came after its output: this turn's
	// The files it handed over (task_files.go, #10511): copied to the computer of the conversation that hears of it.
	files := s.deliverTaskFiles(cctx, t, machine, s.conversationMachine(cctx, s.taskReceiver(cctx, t), ""), text)
	body := receiptBody{Title: t.Title, State: "done", Summary: cmp.Or(clipMarkdown(text, 600), i18n.T(s.lang(cctx), "assistant-tasks.done")), Machine: name, Files: files,
		MachineID: last.MachineID, SessionID: last.SessionID, Reroute: s.rerouteOfTask(cctx, t.ID, t.PlanID)}
	// Persona follows up on a supervised stop through supervisequeue.SigReview or sigIdle after judgment; the receipt need not wait.
	// needs_user waits on the user instead. Read the latest todo in case it changed while reading the reply.
	if current, ok := s.todoNow(t.ID); ok {
		if current.DoneAt == nil && current.Supervision != nil && current.Supervision.StateOf(current) != todobook.ReviewNeedsUser {
			body.Review = &receiptReview{State: taskapp.ReceiptReviewState(current.Supervision.StateOf(current) == todobook.ReviewPending), Criteria: len(current.Supervision.DoneWhen)}
		}
		body.Criteria, body.CriteriaMore = taskapp.BriefCriteriaPreview(s.briefCriteriaNow(current), briefs.CriteriaMost)
		body.PR = s.ownedReplyPR(cctx, current, last.MachineID, last.SessionID, text, replyAt)
	}
	if aborted := proofs.AbortedLabels(last); len(aborted) > 0 {
		body.Summary = taskapp.AnnotateAbortedSubagentReceipt(body.Summary, aborted)
	}
	// One receipt, one judgment and one supervision signal for each turn the runtime closed, whatever tells of its end
	// and however often. The ledger says whether this turn was taken up before; its receipt has one id, so the feed
	// says it too where a manager stopped between the two (task_turns.go).
	end.Recovered = missedStart || t.AutomaticReviewFollowsTurn(end.At)
	turn, again := s.tasks.turns.Take(cctx, t.ID, t.ReopenedAt, last, items, end, named, since, turns.Done, "", "", func(e turns.TurnClose, st string) { s.projectReviewTurn(cctx, t, last, e, st) })
	if again && turn.State != turns.Done {
		return settleTaken // it had an interrupted receipt
	}
	t = releaseReplacedRoundAgents(cctx, s, t, last, gone, proofs, since)
	if !again {
		reconcileBudget()
	}
	handledDecision := read && !stopped && answer != "" && s.decisionReplyTurnEnded(cctx, t, last, items, text)
	cctx = feedwindow.WithTurnAnchor(cctx, last.SessionID, turn.Key, cmp.Or(turn.Open, taskapp.TurnOpenItemID(items)))
	switch id := taskapp.TurnReceiptID(t.ID, turn.Machine, turn.Session, turn.Key); {
	case again && turn.Receipt:
		// Taken up before it had a name, and its receipt went out then (under an id of its own): no second one.
	case id != "" && !s.isLeaderRef(t.Origin):
		// The feed's word outranks the ledger's where it has one: a receipt that is not there yet is written (a manager
		// stopped between the two). Where the feed cannot be asked or written, the ledger's word stands: a turn it has
		// is not handled a second time over a database error.
		if fresh, err := s.appendFeedOnce(cctx, id, t.Origin, feedReceipt, t.ID, body); err != nil {
			s.logf("task %s: receipt: %v", t.ID, err)
		} else {
			again = !fresh
		}
	default:
		if _, err := s.appendFeedAt(cctx, t.Origin, feedReceipt, t.ID, body, time.Now()); err != nil {
			s.logf("task %s: receipt: %v", t.ID, err)
		} else {
			s.tasks.turns.AcknowledgeReceipt(cctx, t.ID) // no name to find it by later: the ledger says it is out
		}
	}
	if s.closedWhileRead(t.ID) {
		sup := false
		if cur, ok := s.todoNow(t.ID); ok {
			sup = cur.Supervision != nil
		}
		s.tasks.turns.RecordJudgment(cctx, t.ID, sup, turns.TaskDoneCheck{}, nil, "done") // nothing to judge: the sweep does not ask again
		return settleTaken
	}
	if handledDecision {
		sup := false
		if cur, ok := s.todoNow(t.ID); ok {
			sup = cur.Supervision != nil
		}
		s.tasks.turns.RecordJudgment(cctx, t.ID, sup, turns.TaskDoneCheck{}, nil, "agent_decision_handled")
		return settleTaken
	}
	if again {
		if s.turnAgain(cctx, t, turn, last, text, replyAt, since, worked) {
			s.releaseReceipt(ctx, t.ID, last.MachineID, last.SessionID, reserved) // the one whose end was told may be released by now
			return settleLater
		}
		return settleTaken
	}
	skipZero := !read || todobook.StoppedOnPerson(last)
	if cur, ok := s.todoNow(t.ID); ok && (cur.Phase == assistantwire.TaskPhaseWaiting || (cur.Supervision != nil && cur.Supervision.StateOf(cur) == todobook.ReviewNeedsUser)) {
		skipZero = true
	}
	s.observeTaskSoftFail(cctx, t, last, items, false, skipZero)
	s.taskNoticeOfStart(cctx, t, name, "done", "", clipMarkdown(text, 1500), taskNoticeOptions{files: files})
	if s.advanceTaskReplyAt(cctx, t, last.MachineID, last.SessionID, text, replyAt) {
		s.tasks.judging.Go(ctx, t.ID, func(ctx context.Context) { s.askAcceptance(ctx, t, last.MachineID, last.SessionID, text) }) // verified, by the supervising assistant or the user (acceptance.go)
	}
	s.taskReport(t, reports.Done, name, [2]string{last.MachineID, last.SessionID}, text, nil)
	s.autoFinishTaskMode(ctx, t, since, worked, true, nil) // the work may be finished: then the todo is done (done.go)
	return settleTaken
}

func (s *Service) softFailTracker() *softfail.Tracker {
	return taskapp.EnsureSoftFailTracker(&s.tasks.softFail)
}

func (s *Service) observeTaskSoftFail(ctx context.Context, t Todo, sess proto.Session, items []proto.Item, isErr, skipZero bool) softfail.Result {
	sess.MachineID = s.canonical(sess.MachineID)
	ro, roErr := s.isReadonlyTaskSession(ctx, sess.MachineID, sess.SessionID)
	if roErr != nil {
		ro = true
	} else if !ro && t.ID != "" {
		stageRO, stageErr := s.readonlyStage(ctx, t.ID)
		ro = stageRO || stageErr != nil
	}
	leader := s.supervisionRoleOf(ctx, sess.SessionID).IsLeader() || s.isLeader(ctx, sess.SessionID) || s.isLeaderSession(sess.MachineID, sess.SessionID)
	res := taskapp.ObserveTaskSoftFail(s.softFailTracker(), sess, s.isMain(ctx, sess.SessionID), leader, ro, items, isErr, skipZero, t.ReopenedAt)
	taskapp.EmitSoftFailNotice(ctx, res, t.ID, t.Origin, func(ctx context.Context, id string) {
		_, _ = s.appendFeedOnce(ctx, id, t.Origin, feedNotice, t.ID, noticeBody{Text: res.NoticeText(s.lang(ctx), t.Title)})
	})
	return res
}

func (s *Service) softFailSuppressesRetry(ctx context.Context, machine string, c proto.Session) bool {
	c.MachineID = s.canonical(cmp.Or(c.MachineID, machine))
	return taskapp.SoftFailSuppressesRetry(s.tasks.softFail.Load(), c, func(sess proto.Session) softfail.Result {
		t, _ := s.taskOf(ctx, sess.MachineID, sess.SessionID)
		return s.observeTaskSoftFail(ctx, t, sess, nil, true, true)
	})
}

// closedWhileRead: task id was closed (accepted, cancelled, closed by hand) while its agent's turn end was read. The
// receipt written for that end says how the turn ended, and that is all: no notice, stage, report, judgment or
// supervision signal for a task that is over (#7539).
func (s *Service) closedWhileRead(id string) bool {
	if t, ok := s.todoNow(id); ok && t.DoneAt == nil {
		return false
	}
	s.logf("task %s: closed while its agent's turn end was read: receipt only", id)
	return true
}

// taskHasNoOpenRound reports whether task id is already closed or resting in a reviewed state with no open round.
func (s *Service) taskHasNoOpenRound(id string) bool {
	cur, ok := s.todoNow(id)
	hasSup := cur.Supervision != nil
	return roundbind.TaskHasNoOpenRound(ok, cur.DoneAt != nil, hasSup, hasSup && cur.Supervision.ResumedAt != nil, cur.Supervision.StateOf(cur))
}

func (s *Service) unheardPeersSettled(ctx context.Context, agents []proto.Session, provenStopped map[[2]string]bool, last proto.Session) turnSettle {
	ok := taskapp.UnheardPeersSettled(ctx, agents, provenStopped, last, s.machineFresh, s.lastTwoTurns, func(c proto.Session) string { e, _ := fleetstate.TurnError(c); return e }, func(c proto.Session) {
		gen, conn := s.tasks.turns.ProofEpoch(c.MachineID)
		s.tasks.turns.NoteOpen(c, conn, gen, s.taskActivityNow)
	}, time.Now())
	if !ok {
		return settleLater
	}
	return settleTaken
}

// emitNativeInterruptedTurn records and reports a native turn abort (Claude Esc / Codex turn_aborted) without judging.
func (s *Service) emitNativeInterruptedTurn(ctx context.Context, t Todo, last proto.Session, machineName string, items []proto.Item, read bool) {
	s.logf("task %s: interrupted: native turn abort on %s/%s", t.ID, last.MachineID, short(last.SessionID))
	where, summary := [2]string{last.MachineID, last.SessionID}, i18n.T(s.lang(ctx), "assistant-tasks.user_stopped")
	body := receiptBody{Title: t.Title, State: "interrupted", Summary: summary, Machine: machineName, Cause: causeUserStopped}
	s.appendInterrupted(ctx, t, SessionRef{MachineID: last.MachineID, SessionID: last.SessionID}, body, false)
	s.tasks.turns.AcknowledgeReceipt(ctx, t.ID)
	if s.closedWhileRead(t.ID) || read && s.taskInboxTurnEnded(ctx, t, last, items, turnread.Silent(items)) && turnread.Silent(items) {
		return
	}
	s.taskInterruptedNotice(ctx, t, where, body, false)
	s.taskReport(t, reports.Interrupted, machineName, where, summary, nil)
}

func (s *Service) releaseReceiptOnly(id string, reserved time.Time) bool {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	return taskapp.ReleaseReceiptOnly(s.tasks.receipted, id, reserved)
}

// releaseReceipt gives back the receipt taskTurnSettled reserved for task id at reserved, when its second look at
// the task's agents did not find them stopped: the node did not answer that time, or one works or waits again. The
// stretch keeps its claim to a receipt, and the turn end is looked at once more after receiptRetryAfter: without
// that, a link that dropped for a moment left the stretch with no receipt and no judgment for good, since nothing
// tells of the same turn end again. A look that finds an agent at work ends there; its own turn end follows.
func (s *Service) releaseReceipt(ctx context.Context, id, machine, sid string, reserved time.Time) {
	if s.releaseReceiptOnly(id, reserved) {
		s.taskTurnEndedAfter(context.WithoutCancel(ctx), machine, sid, time.Now().Add(receiptRetryAfter))
	}
}

// taskTurnEndedAfter persists the look before arming its process-local timer. Recovery uses the same path after a
// manager restart; a storeless service retains the previous memory-only behavior.
func (s *Service) taskTurnEndedAfter(ctx context.Context, machine, sid string, at time.Time) {
	if selected, persisted, arm := persistReceiptRecheck(ctx, s, s.newReceiptRecheck(ctx, machine, sid, at), "persist receipt recheck"); arm {
		s.armReceiptRecheck(selected, persisted)
	}
}

// successorOpens: the owner's message on the card of closed task t (judged done or accepted, not cancelled) started
// started, a new agent for it, after its agents had all stopped, or may have (the start's answer is unknown; started is
// empty then). The owner asks the task for more: it is open again, and the new agent's work is the task's from now (it
// has no send on record for closedTurnReopens, and its first turn may have started before it was linked, while the
// task was still closed). A start that definitely failed (refused, or it never went out: rpc.ErrNotSent) asked for
// nothing, and the task stays as it was (#7539).
func (s *Service) successorOpens(ctx context.Context, t Todo, started proto.Session) {
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	if cur, ok := s.todoNow(t.ID); !ok || cur.DoneAt == nil || !sameInstant(*cur.DoneAt, *t.DoneAt) {
		return // opened already (its new agent's first turn), or moved since
	}
	if err := s.reopenTodo(ctx, t.ID); err != nil {
		s.logf("task %s: reopen for the owner's message: %v", t.ID, err)
		return
	}
	if started.SessionID == "" {
		s.logf("task %s: reopened: the owner's message may have started a new agent for it", t.ID)
		return
	}
	s.logf("task %s: reopened: the owner's message started a new agent for it", t.ID)
	if cur, ok := s.taskOf(ctx, started.MachineID, started.SessionID); ok && cur.ID == t.ID {
		s.taskWorks(codereview.WithTurnStartSource(ctx, started.MachineID, started.SessionID), cur, false, false, time.Time{})
	}
}

// routeToTask sends text straight to the agent of task todoID that most needs it, and keeps it in the conversation as
// the user's (no from: a task card's Message, or a decision the owner made in Lark).
func (s *Service) routeToTask(ctx context.Context, conversation, todoID, text string) (assistantwire.FeedItem, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return assistantwire.FeedItem{}, err
	}
	turn := s.accept.BeginTurn(todoID)
	var err error
	var feedItem assistantwire.FeedItem
	rerouted := false
	if t, ok := s.todoNow(todoID); ok && t.Origin == conversation && t.StartError == "" {
		a, _ := s.accept.Ask(todoID)
		if pending := a.PendingFeedback(); pending != nil {
			rerouted = true
			feedItem, err = s.resumeUserCheckFeedbackRound(ctx, t, conversation, *pending)
			if err == nil {
				err = s.accept.EndFeedback(ctx, todoID, pending.AskedAt)
			}
		} else if t.Supervision.StateOf(t) == todobook.ReviewUserCheck {
			now := time.Now()
			rerouted, err = s.preflightUserCheckFeedbackPipeline(ctx, t, text, now)
			if err == nil && rerouted {
				ask, present := s.accept.Ask(todoID)
				if !present {
					err = i18n.Err("assistant-feishu_cards.already_handled")
				} else {
					var round *acceptfeedback.Round
					round, err = s.accept.BeginFeedback(ctx, todoID, ask.AskedAt, acceptfeedback.Round{At: now.UTC(), Text: text, FeedText: text})
					if err == nil {
						feedItem, err = s.resumeUserCheckFeedbackRound(ctx, t, conversation, *round)
						if err == nil {
							err = s.accept.EndFeedback(ctx, todoID, round.AskedAt)
						}
					}
				}
			}
			if err == nil && !rerouted {
				err = s.reopenTodo(ctx, todoID)
			}
		}
	}
	// Only the round change is serialized: other messages must still join an Agent start in flight.
	turn.End()
	if err != nil {
		return assistantwire.FeedItem{}, err
	}
	if rerouted {
		return feedItem, nil
	}
	return s.routeToTaskChecked(ctx, conversation, todoID, text, nil)
}

// routeVerificationFeedback fences task-level rework to the displayed personal-check round.
// Serialize with Pass through delivery: a definite failed send leaves the same round retryable.
func (s *Service) routeVerificationFeedback(ctx context.Context, conversation, id, asked, text string) (assistantwire.FeedItem, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return assistantwire.FeedItem{}, err
	}
	turn, ok := s.accept.TryTurn(id)
	if !ok {
		return assistantwire.FeedItem{}, i18n.Err("http-status.unavailable")
	}
	defer turn.End()
	t, ok := s.todoNow(id)
	if !ok || t.Origin != conversation || t.Supervision == nil {
		return assistantwire.FeedItem{}, i18n.Err("assistant-feishu_cards.already_handled")
	}
	a, readable, asks := s.accept.Read(id)
	if !readable {
		return assistantwire.FeedItem{}, acceptance.ErrStore
	}
	at, parseErr := time.Parse(timeKeyLayout, asked)
	if !asks || asked == "" || parseErr != nil || !a.AskedAt.Equal(at) || a.Outcome != "" || a.Conclusion || !a.AcceptedAt.IsZero() {
		return assistantwire.FeedItem{}, i18n.Err("assistant-feishu_cards.already_handled")
	}
	// After admission the node may take the words even if the caller leaves.
	// Keep the same round locked through delivery, feed and task writes.
	if err := ctx.Err(); err != nil {
		return assistantwire.FeedItem{}, rpc.NotSent(err)
	}
	ctx, cancel := context.WithTimeout(withOwnerDecisionAnswer(context.WithoutCancel(ctx)), taskStartWait()+agentStartTimeout)
	defer cancel()
	if pending := a.PendingFeedback(); pending != nil {
		item, err := s.resumeUserCheckFeedbackRound(ctx, t, conversation, *pending)
		if err == nil {
			err = s.accept.EndFeedback(ctx, id, pending.AskedAt)
		}
		return item, err
	}
	if t.Supervision.StateOf(t) != todobook.ReviewUserCheck || a.Stale(taskFacts(t)) {
		return assistantwire.FeedItem{}, i18n.Err("assistant-feishu_cards.already_handled")
	}
	now := time.Now()
	rerouted, pipelineErr := s.preflightUserCheckFeedbackPipeline(ctx, t, text, now)
	if pipelineErr != nil {
		return assistantwire.FeedItem{}, pipelineErr
	}
	if rerouted {
		round, beginErr := s.accept.BeginFeedback(ctx, id, a.AskedAt, acceptfeedback.Round{At: now.UTC(), Text: text, FeedText: text})
		if beginErr != nil {
			return assistantwire.FeedItem{}, beginErr
		}
		item, err := s.resumeUserCheckFeedbackRound(ctx, t, conversation, *round)
		if err == nil {
			err = s.accept.EndFeedback(ctx, id, round.AskedAt)
		}
		return item, err
	}
	item, sendErr := s.routeToTaskChecked(ctx, conversation, id, text, func(cur Todo) bool {
		return cur.DoneAt == nil && cur.Origin == conversation && cur.Supervision != nil && cur.Supervision.StateOf(cur) == todobook.ReviewUserCheck && !a.Stale(taskFacts(cur))
	})
	if sendErr != nil && !sendUnknown(sendErr) && writeDelivered(sendErr) == "none" {
		return item, sendErr
	}
	if err := s.reopenTodo(ctx, id); err != nil {
		if sendErr == nil || writeDelivered(sendErr) == "sent" {
			return item, wordsSent{err}
		}
		return item, errors.Join(sendErr, err)
	}
	return item, sendErr
}

// routeToTaskChecked lets automatic decisions recheck their task after slow session/device lookups.
// Direct user messages retain routeToTask's ability to reuse a completed task's agent.
func (s *Service) routeToTaskChecked(ctx context.Context, conversation, todoID, text string, guard func(Todo) bool) (assistantwire.FeedItem, error) {
	return s.routeToTaskAs(ctx, conversation, todoID, text, "", "", guard)
}

// routedRelay marks a routed item the hub wrote for the owner (`relay`): an answer of theirs it put into words for the
// task's agent (a recommendation taken, an option chosen, a reply to a card), as opposed to what they typed to the
// task themselves. Clients draw relayed answers as a compact expandable line (using the optional single-line `answer`
// summary) rather than a user bubble; where a task came from reads only the owner's own words (decision.go).
const routedRelay = "answer"

var agentUnavailable = taskapp.AgentUnavailable

// noAgentCanTake reports whether nothing can receive a decision now: the router found no live Agent or computer, or the
// node explicitly refused a stopped Agent. Other send failures can be transient and must not take the decision.
func noAgentCanTake(err error) bool {
	return taskapp.IsAgentUnavailable(err) || refusedWith(err, proto.CodeAgentStopped)
}

// relayToTask is routeToTaskChecked for what the hub words on the owner's behalf (routedRelay).
// answer is the concise option or reply being relayed, kept on the routed item so clients can draw a compact line
// without parsing the third-person prompt text.
func (s *Service) relayToTask(ctx context.Context, conversation, todoID, text, answer string, guard func(Todo) bool) (assistantwire.FeedItem, error) {
	return s.routeToTaskAs(ctx, conversation, todoID, text, routedRelay, answer, guard)
}

func filterTaskRouteAgents(agents []proto.Session, restricted bool) (live []proto.Session, last proto.Session) {
	return taskapp.FilterTaskRouteAgents(agents, restricted, liveTaskAgents)
}

// routeToTaskAs is routeToTaskChecked; relay marks the routed item it leaves ("": the owner's own words), and answer
// carries the concise label to display when relay is set.
func (s *Service) routeToTaskAs(ctx context.Context, conversation, todoID, text, relay, answer string, guard func(Todo) bool) (assistantwire.FeedItem, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return assistantwire.FeedItem{}, err
	}
	t, ok, err := s.todo(ctx, todoID)
	if err != nil {
		return assistantwire.FeedItem{}, err
	}
	if !ok || t.Origin != conversation {
		return assistantwire.FeedItem{}, i18n.Err("assistant-tasks.route_no_task")
	}
	restricted := relay != "" || guard != nil
	_, ownerAnswer := ownerAnswerContext(ctx)
	live, last := filterTaskRouteAgents(s.taskAgents(ctx, t), restricted)
	live, last = agentdelivery.OwnerAnswerSendableAgents(live, last, ownerAnswer && restricted)
	if len(live) == 0 && (restricted || last.SessionID == "") {
		// A stopped Agent on one machine cannot establish whether a worker on another machine can take the decision.
		reachedAgents, reached := s.taskAgentsReached(ctx, t)
		var currentLast proto.Session
		live, currentLast = filterTaskRouteAgents(reachedAgents, restricted)
		live, currentLast = agentdelivery.OwnerAnswerSendableAgents(live, currentLast, ownerAnswer && restricted)
		if !reached && (!restricted || len(live) == 0) {
			return assistantwire.FeedItem{}, cmp.Or(s.rememberUnlistedDecision(ctx, t, text), i18n.Err("assistant-tasks.route_offline"))
		}
		// A checked route can still use the stopped Agent's launch settings if its row disappeared on the recheck.
		if currentLast.SessionID != "" || relay != "" {
			last = currentLast
		}
	}
	if len(live) == 0 && last.SessionID == "" {
		if err := s.rememberUnlistedDecision(ctx, t, text); err != nil {
			return assistantwire.FeedItem{}, err
		}
	}
	if len(live) == 0 { // every agent has stopped (read-only, #4754): the user's message starts a new one (tasks_successor.go)
		if guard != nil {
			cur, ok := s.todoNow(todoID)
			if !ok || !guard(cur) {
				return assistantwire.FeedItem{}, db.ErrTodoCompleted
			}
		}
		// One new agent per task at a time: a second message while it starts (the owner's next line, or the same one
		// sent again after the app stopped waiting) goes to the agent that start brings up, not to a second one.
		// This also waits for a plan takeover whose predecessor links were already released.
		st, claimed := s.tasks.starts.Claim(todoID)
		if !claimed {
			return s.routeAfterStart(ctx, conversation, todoID, text, relay, answer, guard, st)
		}
		if last.SessionID == "" && ownerAnswer && (relay != "" || guard != nil) {
			last, _ = s.ownerAnswerResumeCandidate(ctx, t)
		}
		if last.SessionID == "" {
			s.tasks.starts.Finish(st, proto.Session{}, false)
			return assistantwire.FeedItem{}, agentUnavailable("assistant-tasks.route_no_agent")
		}
		chosen := false // the owner chose the engine that goes on, and nothing of the stopped Agent came up again
		if ownerAnswer && (relay != "" || guard != nil) {
			owner, _ := ownerAnswerContext(ctx)
			owner.relay, owner.answer = relay, answer
			item, delivered, resumeErr := s.resumeForOwnerAnswer(ctx, t, last, text, guard, owner)
			uncertain := answerResumeUncertain(resumeErr)
			if delivered || !answerResumeCanTakeOver(resumeErr) {
				agent := proto.Session{}
				if delivered {
					agent = last
				}
				s.tasks.starts.Finish(st, agent, uncertain)
				return item, resumeErr
			}
			// A definite refusal started nothing. Record why before the original fallback: a decision answer goes to
			// its supervisor; verification feedback may start a successor below.
			s.noteAnswerTakeover(ctx, conversation, todoID, last, resumeErr)
			runtime, _ := ctx.Value(successorRuntimeKey{}).(string)
			chosen = runtime != "" && stoppedAgent(last) && agentdelivery.NothingResumed(resumeErr)
		}
		if relay != "" || !chosen && agentdelivery.HasDecisionProbe(ctx) {
			// A decision answer never starts a successor on its own, only the one the owner chose. Without a handoff
			// already starting, it is recorded for the supervisor instead.
			s.tasks.starts.Finish(st, proto.Session{}, false)
			return assistantwire.FeedItem{}, agentUnavailable("assistant-tasks.route_agents_stopped")
		}
		// A start that ended between the look at the agents and the claim linked its agent: the text is that one's.
		if c, ok := s.newlyLinkedAgent(t, todoID); ok {
			s.tasks.starts.Finish(st, proto.Session{}, false)
			return s.sendToTaskAgent(ctx, conversation, todoID, c, text, relay, answer, guard)
		}
		if exitText(text) { // what it would close is closed: no new agent, and a closed task stays closed (#7539)
			s.tasks.starts.Finish(st, proto.Session{}, false)
			return assistantwire.FeedItem{}, i18n.Err("assistant-tasks.route_agents_exited")
		}
		started, err := s.startTaskSuccessor(ctx, t, last, text)
		_, uncertain := errors.AsType[*uncertainTaskStart](err)
		if hubClosedTask(&t) && (err == nil || uncertain) { // a start that never went out asked for nothing
			s.successorOpens(ctx, t, started) // before a message that waited for the start goes to its agent
		}
		s.tasks.starts.Finish(st, started, uncertain)
		if err != nil {
			return assistantwire.FeedItem{}, agentdelivery.SuccessorStarted(ctx, err)
		}
		_, replyImgs, _ := taskapp.DecisionReplyImagesFromContext(ctx)
		it, err := s.appendFeedAt(ctx, conversation, feedRouted, todoID, taskapp.RoutedSuccessorBody(cmp.Or(text, taskapp.DecisionReplyChoice(text, len(replyImgs), decisionTextMax)), started), time.Now())
		if err != nil { // the new agent has the text as its first message
			return assistantwire.FeedItem{}, wordsSent{err}
		}
		return it, nil
	}
	return s.sendToTaskAgent(ctx, conversation, todoID, pickTaskAgent(live), text, relay, answer, guard)
}

// routeAfterStart waits for task todoID's agent start st, then sends text to the new agent it started. Only a start
// known to have started none lets the message route again, which may start one. The wait goes
// on when the app stops waiting, as the start does, so the text is not lost; it is bounded by taskStartWait.
// relay/answer identify an owner's decision relayed by the hub: such an answer never starts another Agent, but it
// does wait for a handoff that is already bringing the replacement up.
func (s *Service) routeAfterStart(ctx context.Context, conversation, todoID, text, relay, answer string, guard func(Todo) bool, st taskapp.StartClaim) (assistantwire.FeedItem, error) {
	c, err := st.Wait(taskStartWait(), relay != "")
	if err != nil {
		return assistantwire.FeedItem{}, err
	}
	if c.SessionID == "" {
		// The plan-start callback releases the claim after linking, without carrying the session. Re-read the
		// task: its replacement Agent is linked now. A failed start finds no live Agent and refuses (relay) or
		// starts a successor (ordinary words), as a direct route would.
		return s.routeToTaskAs(context.WithoutCancel(ctx), conversation, todoID, text, relay, answer, guard)
	}
	s.logf("task %s: a message waited for its new agent %s/%s", todoID, c.MachineID, short(c.SessionID))
	return s.sendToTaskAgent(context.WithoutCancel(ctx), conversation, todoID, c, text, relay, answer, guard)
}

func (s *Service) newlyLinkedAgent(t Todo, todoID string) (proto.Session, bool) {
	cur, ok := s.todoNow(todoID)
	if !ok {
		return proto.Session{}, false
	}
	prev := make([][2]string, len(t.Agents))
	for i, a := range t.Agents {
		prev[i] = [2]string{a.MachineID, a.SessionID}
	}
	var cands []proto.Session
	for _, a := range cur.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil && a.StartError == "" {
			cands = append(cands, proto.Session{MachineID: a.MachineID, SessionID: a.SessionID, Cwd: a.Cwd, Agent: a.Agent})
		}
	}
	return taskapp.NewlyLinkedAgent(prev, cands)
}

var (
	withTaskDecisionSend    = taskapp.WithTaskDecisionSend
	taskDecisionSend        = taskapp.TaskDecisionSend
	decisionSendClientMsgID = taskapp.DecisionSendClientMsgID
)

type ownerDecisionAnswer struct {
	relay, answer  string
	item           assistantwire.FeedItem
	feedErr        error
	guard          func() error
	startSucceeded bool
}

type ownerDecisionAnswerKey struct{}

// withOwnerDecisionAnswer marks a request through an owner-facing answer endpoint or chat action. Automatic deadline
// defaults and supervisor/model settlement do not carry this marker: only these answers may resume a stopped Agent
// (#24559). The concise answer is already the existing relay/answer argument.
func withOwnerDecisionAnswer(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerDecisionAnswerKey{}, &ownerDecisionAnswer{})
}

func ownerAnswerContext(ctx context.Context) (*ownerDecisionAnswer, bool) {
	a, ok := ctx.Value(ownerDecisionAnswerKey{}).(*ownerDecisionAnswer)
	return a, ok && a != nil
}

// sendToTaskAgent sends text to c, an agent of task todoID, and keeps it in conversation's feed (routeToTaskAs).
func (s *Service) sendToTaskAgent(ctx context.Context, conversation, todoID string, c proto.Session, text, relay, answer string, guard func(Todo) bool) (assistantwire.FeedItem, error) {
	_, machineKnown := s.device(ctx, c.MachineID)
	if !machineKnown && (!agentdelivery.IsAGYDecisionAddress(c.SessionID) || !agentdelivery.HasDecisionProbe(ctx)) {
		return assistantwire.FeedItem{}, agentUnavailable("assistant-tasks.route_offline")
	}
	target := c
	if guard != nil {
		cur, ok := s.todoNow(todoID)
		if !ok {
			return assistantwire.FeedItem{}, db.ErrTodoNotFound
		}
		if !guard(cur) {
			return assistantwire.FeedItem{}, db.ErrTodoCompleted
		}
		if agentdelivery.IsAGYDecisionAddress(c.SessionID) && agentdelivery.HasDecisionProbe(ctx) {
			link, _ := ownerAnswerLink(cur, c)
			target = agentdelivery.PinDecisionSession(c, cmp.Or(link.SessionID, c.SessionID))
			ctx = s.withDecisionLink(ctx, todoID, target, link)
		}
	}
	params := map[string]any{"session_id": target.SessionID, "text": text, "message_source": prompts.SentSource(conversation, text)}
	feedText, replyDigest := taskapp.ApplyReplyImagesToParams(ctx, params, text, decisionTextMax)
	if agentdelivery.DecisionResumeCompaction(ctx) {
		params["compact_if_full"] = true
	}
	var clientMsgID string
	if askedAt, ok := taskDecisionSend(ctx); ok {
		clientMsgID = taskapp.DecisionSendClientMsgIDWithImages(todoID, askedAt, target.SessionID, text, replyDigest)
		if err := agentdelivery.PrepareDecisionRecipient(ctx, target, clientMsgID); err != nil {
			return assistantwire.FeedItem{}, err
		}
		params["client_msg_id"] = clientMsgID
	}
	if !machineKnown {
		return assistantwire.FeedItem{}, agentUnavailable("assistant-tasks.route_offline")
	}
	// An offline row a node before #4754 lists is resumed first: that can take minutes, and goes on when the phone
	// stops waiting, as a send from the chat does.
	wait := liveSendWait
	if c.Status == proto.StatusOffline {
		wait = 5 * time.Minute
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
	defer cancel()
	// The owner's words to the task reopen it (#6726, #7539): this task only, should its agent have gone to another one
	// since its agents were read (routeToTaskAs).
	note, err := s.noteAgentSend(sctx, conversation, c.MachineID, c.SessionID, todoID, text)
	if err != nil { // not sent: it would not reopen the task after a manager restart
		s.logf("task %s: card message: %v", todoID, err)
		return assistantwire.FeedItem{}, i18n.Err("assistant-tasks.route_not_kept")
	}
	_, ownerAns := ownerAnswerContext(ctx)
	if (ownerAns || devicewire.IsOwnerAnswer(ctx)) && s.autonomyEngine().DetectExternalDataTurn(text, nil, false) == "" {
		s.autonomyEngine().PrepareOwnerSend(s.canonical(c.MachineID), c.SessionID, clientMsgID, text, params, time.Now())
	} else {
		todo, _ := s.todoNow(todoID)
		s.autonomyEngine().PutContentTaint(params, s.autonomyEngine().PropagateTaskTaint(ctx, "", conversation, todo.InboxItem, "", text, time.Now()))
	}
	if err := agentdelivery.CheckDecisionRecipient(sctx, s.decisionRecipientSessions); err != nil {
		note.sent(sctx, err)
		return assistantwire.FeedItem{}, err
	}
	err = agentdelivery.SendTaskMessage(sctx, c.MachineID, DeviceSessionSend, params, s.call, afterNodeWrite)
	reconciled := err != nil && writeDelivered(err) == "unknown" &&
		agentdelivery.TaskDecisionEcho(sctx, c.MachineID, c.SessionID, clientMsgID, s.decisionRecipientSessions, s.call)
	if reconciled {
		s.logf("task %s: decision send to %s/%s was unconfirmed (%v) but found in transcript", todoID, c.MachineID, short(c.SessionID), err)
		err = nil
	}
	postCtx := sctx
	if reconciled || (err == nil && sctx.Err() != nil) {
		var postCancel context.CancelFunc
		postCtx, postCancel = context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer postCancel()
	}
	note.sent(postCtx, err)
	if err != nil {
		return assistantwire.FeedItem{}, screencard.Refusal(ctx, s, c, err) // a dialog_open refusal names the agent and the dialog (#7343)
	}
	s.tasks.softFail.Load().Reset(s.canonical(c.MachineID), c.SessionID)
	it, err := s.appendFeedAt(postCtx, conversation, feedRouted, todoID, agentdelivery.RoutedAnswerBody(ctx, c, feedText, relay, answer), time.Now())
	if err != nil { // its agent has the text
		return assistantwire.FeedItem{}, wordsSent{err}
	}
	return it, nil
}
