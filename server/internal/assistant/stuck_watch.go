package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/stallpolicy"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	taskprojection "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/watchstall"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The stuck watch is the hub's backstop for a supervised task nobody moves: one whose Agent did not start (after the
// automatic retries, start_auto_retry.go, or at once for a definite failure), that was handed out and never got an
// Agent, whose Agents all stopped, or whose Agent is open but showed no progress for stuckAfter. The watch wakes the
// task's own supervisor with a stuck signal. If the task remains untouched for stuckEscalateAfter, the main
// conversation receives stuck_escalated with the original wake's delivery evidence.
//
// Each stretch has a key and one escalation. Deadline stretches repeat with backoff. Both stages are kept
// in a durable ledger (stuckWatchKey) so a restart neither repeats nor forgets them. Waits that are someone's on
// purpose are left to their own mechanisms: a park whose time has not come, a decision with the owner (needs_user), the
// owner's check (user_check), a finished stretch waiting for review, an Agent waiting for an answer, a start that is
// queued or on its way.

const stuckWatchKey = "assistant.stuck_watch"

var (
	// stuckAfter is how long an open task may go with no Agent progress before its supervisor is woken.
	stuckAfter = 60 * time.Minute
	// stuckEscalateAfter is measured from issuing the wake, including time spent waiting to deliver it.
	stuckEscalateAfter = 30 * time.Minute
	// stuckFailedLookback: a failed start older than this is left to the to-do list (no wake after a long outage of
	// the watch itself, or on its first run, for starts nobody wanted any more).
	stuckFailedLookback = 24 * time.Hour
	// stuckWakesPerPass bounds new wakes in one pass, so a first run over many old tasks does not flood anyone.
	stuckWakesPerPass = 5
)

// The causes a stuck stretch has.
const (
	stuckFailed     = supervisequeue.StuckFailed
	stuckNotStarted = supervisequeue.StuckNotStarted
	stuckStopped    = supervisequeue.StuckStopped
	stuckNoProgress = supervisequeue.StuckNoProgress
	stuckOverdue    = supervisequeue.StuckOverdue
)

// stuckIncident is one stuck stretch of one to-do: what was told, to whom and when.
type stuckIncident = supervisequeue.Incident

func matchesWake(inc *stuckIncident, g superviseSignal) bool {
	return g.Kind == sigStuck && g.Key == inc.Key ||
		g.Kind == sigFailed && inc.Cause == stuckFailed && g.Generation.Equal(inc.WokeAt)
}

func (s *Service) noteStuckWakeReceived(ctx context.Context, to string, msg relayMsg, signals []superviseSignal) {
	if !slices.ContainsFunc(signals, func(g superviseSignal) bool { return g.Kind == sigStuck || g.Kind == sigFailed }) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), relayWriteTimeout)
	defer cancel()
	s.updateStuckLedger(ctx, func(doc *stuckLedger) bool {
		changed := false
		for _, g := range signals {
			if inc := doc.Incidents[g.Todo]; inc != nil && inc.Supervisor == to && inc.ReceivedAt.IsZero() && matchesWake(inc, g) {
				inc.ReceivedAt, inc.QueuedAt, changed = time.Now().UTC(), msg.QueuedAt, true
			}
		}
		return changed
	})
}

type stuckWakeDelivery struct {
	Phase           supervisequeue.WakePhase `json:"phase"`
	QueueAgeSeconds int64                    `json:"queue_age_seconds"`
	Blocker         string                   `json:"blocker"`
}

func (s *Service) stuckWakeDelivery(ctx context.Context, cfg Settings, escalation superviseSignal, inc stuckIncident) stuckWakeDelivery {
	now, lang := escalation.At, s.lang(ctx)
	since, until := inc.WokeAt, now
	phase, reason := supervisequeue.WakeConfirming(), "assistant-conversations.stuck_wait_unconfirmed"
	var msg relayMsg
	var pos, total int
	b := &s.relays
	b.mu.Lock()
	turn := b.ownerTurns[inc.Supervisor]
	if s.relayLocked(ctx) {
		q := b.st.Queue[inc.Supervisor]
		for i, m := range q {
			signals, _ := decodeDigestSignals(m.Signals)
			if slices.ContainsFunc(signals, func(g superviseSignal) bool { return g.Todo == escalation.Todo && matchesWake(&inc, g) }) {
				msg, pos, total = m, i+1, len(q)
				break
			}
		}
		for _, kind := range []string{sigStuck, sigFailed} {
			key := (superviseSignal{Todo: escalation.Todo, Kind: kind}).id()
			if matchesWake(&inc, b.st.SupervisePending[key]) {
				phase, reason = supervisequeue.WakeQueued(), "assistant-conversations.stuck_wait_dispatch"
				break
			}
		}
	}
	b.mu.Unlock()
	// A receipt is recorded before a confirmed relay leaves the queue.
	s.readStuckLedger(ctx, func(doc *stuckLedger) {
		if current := doc.Incidents[escalation.Todo]; current != nil && current.Key == inc.Key && current.WokeAt.Equal(inc.WokeAt) {
			inc.ReceivedAt, inc.QueuedAt = current.ReceivedAt, current.QueuedAt
		}
	})
	if !inc.ReceivedAt.IsZero() {
		since = cmp.Or(inc.QueuedAt, since)
		until, phase, reason = inc.ReceivedAt, supervisequeue.WakeDelivered(), "assistant-conversations.stuck_wait_action"
	} else if pos > 0 || inc.Cause == stuckOverdue && phase == supervisequeue.WakeQueued() {
		// A deferred deadline wake can still be in the outbox before relay admission.
		since = cmp.Or(msg.queuedSince(), since)
		machine := s.directionMachine(ctx, cfg, inc.Supervisor)
		if reason = msg.attemptWaitKey(); reason != "" {
			msg.TriedAt = cmp.Or(msg.TriedAt, msg.DoubtedAt)
			if arrived, err := s.relayArrived(machine, inc.Supervisor, msg); arrived {
				phase, reason = supervisequeue.WakeDelivered(), "assistant-conversations.stuck_wait_action"
			} else if msg.DeliveryQueued && err == nil {
				phase = supervisequeue.WakeQueued()
			} else {
				phase = supervisequeue.WakeConfirming()
			}
		} else {
			c, _ := s.session(ctx, machine, inc.Supervisor)
			blocker := relaypriority.DescribeRelayWait(lang, c.Status == proto.StatusWorking, c.Starting,
				!turn.at.IsZero() && now.Sub(turn.at) < s.relays.timings().maxTurn, msg.Due.After(now),
				c.Status == proto.StatusOffline || s.a2aTargetMachineOffline(ctx, a2aRef{Machine: machine, Session: inc.Supervisor}), pos, total)
			return stuckWakeDelivery{Phase: supervisequeue.WakeQueued(), QueueAgeSeconds: int64(max(now.Sub(since), 0) / time.Second), Blocker: blocker}
		}
	}
	return stuckWakeDelivery{Phase: phase, QueueAgeSeconds: int64(max(until.Sub(since), 0) / time.Second), Blocker: i18n.T(lang, reason)}
}

// stuckLedger is the durable document of the stuck watch: incidents and automatic start retries, by to-do.
type stuckLedger struct {
	Incidents supervisequeue.Incidents     `json:"incidents,omitempty"`
	Retries   map[string]*startAutoRetries `json:"retries,omitempty"`
}

type stuckBook struct {
	mu     sync.Mutex
	loaded bool
	doc    stuckLedger
}

// loadStuckLocked reads the ledger once (b.mu held). A failed read is tried again on the next use.
func (s *Service) loadStuckLocked(ctx context.Context) bool {
	b := &s.stuck
	if b.loaded {
		return true
	}
	if st := s.store(); st != nil {
		var doc stuckLedger
		if _, err := st.Setting(ctx, stuckWatchKey, &doc); err != nil {
			s.logf("stuck watch: read ledger: %v", err)
			return false
		}
		b.doc = doc
	}
	b.loaded = true
	return true
}

// updateStuckLedger changes the ledger under its lock and saves it when change says it changed.
func (s *Service) updateStuckLedger(ctx context.Context, change func(*stuckLedger) bool) {
	b := &s.stuck
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadStuckLocked(ctx) || !change(&b.doc) {
		return
	}
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, stuckWatchKey, b.doc); err != nil {
			s.logf("stuck watch: save ledger: %v", err)
		}
	}
}

// readStuckLedger reads the ledger under its lock.
func (s *Service) readStuckLedger(ctx context.Context, read func(*stuckLedger)) {
	b := &s.stuck
	b.mu.Lock()
	defer b.mu.Unlock()
	if s.loadStuckLocked(ctx) {
		read(&b.doc)
	}
}

// stuckCase is what the watch found stuck about one to-do now.
type stuckCase struct {
	cause, key, detail string
	since              time.Time
	minutes            int
}

func watchStallCase(cfg watchstall.Settings, t Todo, now time.Time) (stall stuckCase, ok, maxDue bool) {
	p := t.Supervision.parking() // nil-safe receiver
	if t.DoneAt != nil || p == nil || p.Evidence == nil {
		return stuckCase{}, false, false
	}
	c, ok := watchstall.EvaluateWatch(cfg, p.WatchStopped, p.Evidence.Kind, p.Evidence.Watch, p.WatchObservation, p.At, p.Until, now)
	if !ok {
		return stuckCase{}, false, false
	}
	// An unchanged reading keeps its key even when the local max wait is also due.
	maxWait, _ := watchstall.Bounds(cfg, *p.Evidence.Watch)
	maxDue = maxWait > 0 && !p.At.IsZero() && now.Sub(p.At) >= maxWait
	return stuckCase{cause: c.Cause, key: c.Key, detail: c.Detail, since: c.Since, minutes: int(c.Elapsed.Minutes())}, true, maxDue
}

// stuckHandledAt is the root name for the shared handled-at rule in stallpolicy.
func stuckHandledAt(v *Supervision) time.Time {
	if v == nil {
		return time.Time{}
	}
	var reviewAt time.Time
	if r := triageLatestReview(v); r != nil {
		reviewAt = r.At
	}
	return stallpolicy.HandledAt(reviewAt, v.FollowedUpAt)
}

func stuckOf(t Todo, agents []proto.Session, starting bool, progressAt, now time.Time) (stuckCase, bool) {
	v := t.Supervision
	if v == nil || t.Cancelled() {
		return stuckCase{}, false
	}
	var doneAt, parkUntil, supProgressAt time.Time
	if t.DoneAt != nil {
		doneAt = *t.DoneAt
	}
	if p := v.parked(); p != nil {
		parkUntil = p.Until
	}
	if v.Progress != nil {
		supProgressAt = v.Progress.At
	}
	active := activeTodoAgents(t)
	linked := make([]time.Time, len(active))
	for i, a := range active {
		linked[i] = a.LinkedAt
	}
	cause, since, key, minutes, ok := taskapp.EvaluateStuckTask(
		t.failedStart(), t.Cancelled(), t.DoneAt != nil, v.Waits != nil, starting,
		doneAt, t.CreatedAt, t.ReopenedAt, v.state(t), parkUntil,
		stuckHandledAt(v), progressAt, supProgressAt, len(t.Agents), linked, agents,
		now, stuckFailedLookback, stuckAfter,
	)
	if !ok {
		return stuckCase{}, false
	}
	// A declared quiet window only covers a genuinely working-but-silent Agent. A stopped
	// Agent, a vanished session (not_started/stopped) and the owner-wait rules still speak.
	if cause == stuckNoProgress && stallpolicy.Active(v.QuietUntil, now) {
		return stuckCase{}, false
	}
	return stuckCase{cause: cause, since: since, key: key, minutes: minutes}, true
}

func stuckDetail(t Todo, c stuckCase, retries *startAutoRetries, agents []proto.Session, proven map[[2]string]bool) string {
	detail := supervisequeue.StuckTaskDetail(c.cause, c.minutes, startfailure.FormatStoredReason(t.StartError), autoRetrySummary(retries))
	if c.cause == stuckStopped {
		if holders := taskSettleHolders(t, agents, proven, nil); holders != "" {
			detail += "; settle held by: " + holders
		} else if t.Supervision != nil && t.Supervision.ResumedAt != nil {
			detail += "; all agents stopped, awaiting completion judgment for latest round"
		}
	}
	return detail
}

// realProgressAt is the latest real progress the hub saw of t's listed Agents (supervise_progress.go).
func (s *Service) realProgressAt(agents []proto.Session) time.Time {
	var at time.Time
	b := &s.supervise.progress
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range agents {
		if w := b.m[[2]string{c.MachineID, c.SessionID}]; w != nil {
			at = w.Latest(at, false)
		}
	}
	return at
}

// stuckStartQueued reports a start that is waiting or on its way. Its queue reports wait details independently.
func (s *Service) stuckStartQueued(ctx context.Context, t Todo) bool {
	if len(t.Agents) > 0 {
		return s.taskStartOnWay(t.ID)
	}
	_, waiting := s.stuckStart(ctx, t, nil)
	return waiting
}

// stuckStart checks a no-Agent to-do against the current execution binding. A reused to-do keeps its original
// PlanID (possibly empty), and an open plan card has no execution binding.
func (s *Service) stuckStart(ctx context.Context, t Todo, history func(context.Context) ([]*TaskPlan, error)) (dispatchedAt time.Time, waiting bool) {
	if s.taskStartOnWay(t.ID) {
		return time.Time{}, true
	}
	p, i, err := s.currentPlanAssignmentIn(ctx, t, history)
	if err != nil && (!errors.Is(err, errTaskNotInPlan) || t.PlanID != "") {
		return time.Time{}, true // no reliable current assignment to diagnose
	}
	var task PlanTask
	if p != nil && p.State == planStarted && !p.Tasks[i].Skipped {
		task = p.Tasks[i]
		dispatchedAt = p.UpdatedAt
		if brief, ok := s.briefOfTodo(t.ID); ok {
			for _, event := range slices.Backward(brief.Log) {
				if event.Kind == briefEventDispatch && event.Todo == t.ID && event.PlanID == p.ID {
					dispatchedAt = event.At
					break
				}
			}
		}
	}
	if task.Queue != nil {
		return dispatchedAt, true
	}
	if len(t.After) > 0 || len(task.After) > 0 || task.RequestGate != "" {
		readiness, err := s.readTodoReadiness(ctx, t, task, false)
		if err != nil || !readiness.ready() {
			return dispatchedAt, true
		}
	}
	return dispatchedAt, false
}

// A grouping to-do's deadline waits on its unfinished children unless the parent has work of its own.
func (s *Service) stuckParentWaiting(t Todo, dispatchedAt time.Time) bool {
	return len(t.Agents) == 0 && dispatchedAt.IsZero() &&
		slices.ContainsFunc(s.realPartOfChildren(t), func(child Todo) bool {
			return !child.Cancelled() && !child.closedForGood()
		})
}

type stuckWatchReads struct {
	lists   machineSessions
	history func(context.Context) ([]*TaskPlan, error)
}

// stuckWatch is one pass of the stuck watch (see above) at now, with the reads shared by the supervision tick. It
// returns the signals it raised.
func (s *Service) stuckWatch(ctx context.Context, now time.Time, reads *stuckWatchReads) []superviseSignal {
	if reads == nil {
		reads = &stuckWatchReads{lists: machineSessions{}, history: s.planHistoryOnce()}
	}
	lists := reads.lists
	cfg, loc := s.settings(ctx), s.location(ctx)
	tasks := s.todosWhere(ctx, "*", func(t *Todo) bool {
		return t.Supervision != nil && (t.DoneAt == nil || t.failedStart())
	})
	_, _ = loadTodoPlans(ctx, s, tasks)
	// Only a stopped stretch needs a history fallback. Bound the extra node
	// reads across the entire pass, independently of the normal list cache.
	historyCtx, cancel := context.WithTimeout(ctx, agentReachMax)
	defer cancel()
	var cases []supervisequeue.Observation
	pending := s.autopullPendingCards()
	open := map[string]bool{}
	heldDeadline := map[string]bool{}
	unread := map[string]bool{} // its machines could not be asked: its stretch, if any, is kept as it is
	for _, t := range tasks {
		open[t.ID] = true
		if t.Supervision.state(t) == reviewUserCheck || t.Cancelled() || t.CancelledAt != nil {
			continue
		}
		due, has := t.dueBy(loc)
		past := has && !now.Before(due) && t.DoneAt == nil
		if past && t.Supervision.parking() == nil && (autopullPendingHasTodoCard(pending, t) || s.deadlineHeld(t)) {
			heldDeadline[t.ID] = true
			continue
		}
		c, ok, maxDue := watchStallCase(cfg.Settings, t, now)
		var agents []proto.Session
		var dispatchedAt time.Time
		starting := false
		if t.DoneAt == nil && !maxDue {
			agents = s.taskAgentsIn(ctx, t, lists)
			if slices.ContainsFunc(activeTodoAgents(t), func(a TodoAgent) bool { return lists[a.MachineID].err != nil }) {
				unread[t.ID] = true
				continue // a machine that did not answer is not evidence of a stop
			}
			if len(t.Agents) == 0 {
				dispatchedAt, starting = s.stuckStart(ctx, t, reads.history)
			} else {
				starting = s.stuckStartQueued(ctx, t)
			}
		}
		moved := []time.Time{s.realProgressAt(agents)}
		progress := stuckHandledAt(t.Supervision)
		if !ok && (t.failedStart() || len(t.Agents) > 0 || !dispatchedAt.IsZero()) {
			c, ok = stuckOf(t, agents, starting, stallpolicy.Later(dispatchedAt, moved[0]), now)
		}
		if past && !maxDue && !starting && c.cause != stuckStopped && !s.stuckParentWaiting(t, dispatchedAt) {
			plan, i, _ := s.currentPlanAssignmentIn(ctx, t, reads.history)
			cur := stallpolicy.CurrentTask{}
			if plan != nil && i >= 0 {
				cur = stallpolicy.NewCurrentTask(t.ID, plan.Tasks[i].DueSource, plan.Tasks[i].Due)
			}
			v := t.Supervision
			ri := stallpolicy.NewRoundInput().WithReopened(t.ReopenedAt).WithResumed(v.ResumedAt)
			for _, a := range activeTodoAgents(t) {
				ri = ri.AddAgent(stallpolicy.NewAgentLink(a.LinkedAt, true))
				moved = append(moved, a.LinkedAt)
			}
			if v.Progress != nil {
				moved = append(moved, v.Progress.At)
			}
			due = stallpolicy.EffectiveCurrentDue(due, todoDueString(t), cur, ri, v.ExpectMinutes)
			oc, eligible := stallpolicy.OverdueStuck(stallpolicy.NewOverdueInput(
				due, now, v.state(t), t.Cancelled(), t.DoneAt != nil, v.Waits != nil, starting, progress, stuckAfter, 0))
			// A derived deadline waits while the task moves.
			if eligible && (!taskprojection.MovingWithin(agents, moved, now, stuckAfter) || !committedDue(t, plan, loc).IsZero()) {
				c = stuckCase{cause: oc.Cause(), since: oc.Since(), minutes: oc.Minutes(), key: oc.Key()}
				ok = true
				for _, a := range activeTodoAgents(t) {
					progress = stallpolicy.Later(progress, a.LinkedAt)
				}
			} else if !now.Before(due) {
				heldDeadline[t.ID] = true
				if v.parking() == nil {
					continue
				}
			}
		}
		if past && starting {
			heldDeadline[t.ID] = true
		}
		if !ok {
			continue
		}
		var escalateSeconds int
		if watchstall.IsCause(c.cause) {
			escalateSeconds = int(watchstall.EscalateDuration(cfg.Settings) / time.Second)
		} else {
			var retries *startAutoRetries
			if c.cause == stuckFailed {
				retries = s.startAutoRetriesOf(ctx, t.ID)
			}
			var proven map[[2]string]bool
			if c.cause == stuckStopped {
				if withHistory := s.stoppedHistory(historyCtx, t, agents, supersededAgents(t, agents)); len(withHistory) > len(agents) {
					agents = withHistory
					s.watchTurn(ctx, t, agents)
				}
				proven = s.roundProofs(ctx, t, agents).ProvenSet(agents)
			}
			c.detail = stuckDetail(t, c, retries, agents, proven)
		}
		cases = append(cases, supervisequeue.ObserveStall(t.ID, c.key, c.cause, s.effectiveSupervisor(ctx, cfg, t),
			c.detail, c.minutes, escalateSeconds, now, progress))
	}
	var notices []supervisequeue.Notice
	s.updateStuckLedger(ctx, func(doc *stuckLedger) bool {
		var changed bool
		notices, changed = doc.Incidents.Sweep(cases, unread, heldDeadline, cfg.Main, stuckEscalateAfter, stuckWakesPerPass)
		for id := range doc.Retries {
			if !open[id] {
				delete(doc.Retries, id) // closed for good: its retries are history
				changed = true
			}
		}
		return changed
	})
	var out []superviseSignal
	for _, n := range notices {
		id, minutes, escalation, inc := n.Delivery()
		g := superviseSignal{Todo: id, Kind: sigStuck, Key: inc.Key, Detail: inc.Detail, Minutes: minutes, At: now}
		if escalation {
			g.Kind, g.To, g.Recipient = sigStuckEscalated, cfg.Main, inc.Supervisor
			g.Key, g.Minutes = "escalated@"+inc.Key, int(now.Sub(inc.WokeAt).Minutes())
			delivery := s.stuckWakeDelivery(ctx, cfg, g, inc)
			g.WakeDelivery = &delivery
			g.Detail = delivery.Phase.Detail(s.lang(ctx), time.Duration(delivery.QueueAgeSeconds)*time.Second, short(g.Recipient), delivery.Blocker, g.Detail)
		}
		out = append(out, g)
		s.signal(g)
	}
	return out
}

// noteFailedStartWake shares the immediate failed event with the watch's escalation backstop.
func (s *Service) noteFailedStartWake(ctx context.Context, t Todo, now time.Time) bool {
	c, ok := stuckOf(t, nil, false, time.Time{}, now)
	if !ok || c.cause != stuckFailed {
		return true
	}
	sup := s.effectiveSupervisor(ctx, s.settings(ctx), t)
	detail := stuckDetail(t, c, s.startAutoRetriesOf(ctx, t.ID), nil, nil)
	fresh := true
	s.updateStuckLedger(ctx, func(doc *stuckLedger) bool {
		if inc := doc.Incidents[t.ID]; inc != nil && inc.Key == c.key {
			fresh = false
			return false
		}
		if doc.Incidents == nil {
			doc.Incidents = map[string]*stuckIncident{}
		}
		doc.Incidents[t.ID] = &stuckIncident{Key: c.key, Cause: c.cause, Supervisor: sup, Detail: detail, WokeAt: now.UTC()}
		return true
	})
	return fresh
}

// stuckSignalHolds: stuck signal g still names the to-do's current stretch, and for an escalation, one its supervisor
// has not taken up since.
func (s *Service) stuckSignalHolds(ctx context.Context, g superviseSignal) bool {
	t, ok := s.todoNow(g.Todo)
	if !ok || t.Supervision == nil || t.Cancelled() || t.Supervision.state(t) == reviewUserCheck {
		return false
	}
	holds, watchCause := false, false
	var cause string
	var wokeAt time.Time
	s.readStuckLedger(ctx, func(doc *stuckLedger) {
		inc := doc.Incidents[g.Todo]
		if inc == nil {
			return
		}
		watchCause = watchstall.IsCause(inc.Cause)
		if !inc.HandledAt.IsZero() || stuckHandledAt(t.Supervision).After(inc.WokeAt) ||
			t.ReopenedAt != nil && t.ReopenedAt.After(inc.WokeAt) {
			return
		}
		for _, a := range activeTodoAgents(t) {
			if a.LinkedAt.After(inc.WokeAt) {
				return
			}
		}
		if inc.Cause == stuckFailed && (!t.failedStart() || t.DoneAt.After(inc.WokeAt)) {
			return
		}
		switch g.Kind {
		case sigStuck:
			holds = inc.Key == g.Key
		case sigStuckEscalated:
			holds = inc.MatchesEscalation(g.Key)
		}
		cause, wokeAt = inc.Cause, inc.WokeAt
	})
	if !watchCause && (t.DoneAt != nil && !t.failedStart() || t.Supervision.Waits != nil || s.stuckStartQueued(ctx, t)) {
		return false
	}
	if !holds {
		return false
	}
	if watchstall.IsCause(cause) {
		_, still, _ := watchStallCase(s.settings(ctx).Settings, t, time.Now())
		return still
	}
	if cause != stuckNotStarted && cause != stuckOverdue {
		return holds
	}
	// A signal restored from the outbox can reach delivery before the first watch pass prunes the old incident.
	t, ok = s.todoNow(g.Todo)
	if !ok || t.Supervision == nil || t.DoneAt != nil || t.Cancelled() || t.CancelledAt != nil {
		return false
	}
	if g.deadlineWake() {
		cfg := s.settings(ctx)
		if resumed := t.Supervision.ResumedAt; resumed != nil && resumed.After(wokeAt) {
			plan, _, err := s.currentPlanAssignmentIn(ctx, t, nil)
			if err != nil && !errors.Is(err, errTaskNotInPlan) || committedDue(t, plan, s.location(ctx)).IsZero() {
				return false
			}
		}
		if !t.overdue(time.Now(), s.location(ctx)) || s.deadlineHeld(t) || autopullPendingHasTodoCard(s.autopullPendingCards(), t) ||
			g.Kind == sigStuckEscalated && (g.To != cfg.Main || g.Recipient == cfg.Main || g.Recipient != s.effectiveSupervisor(ctx, cfg, t)) {
			return false
		}
	}
	if len(t.Agents) != 0 {
		return cause == stuckOverdue && !s.stuckStartQueued(ctx, t)
	}
	at, waiting := s.stuckStart(ctx, t, nil)
	if cause == stuckOverdue {
		return !waiting && !s.stuckParentWaiting(t, at)
	}
	return !at.IsZero() && !waiting && !at.After(wokeAt)
}

func (s *Service) deadlineHeld(t Todo) bool {
	a, readable, has := s.askCopyReadable(t.ID)
	return !readable || has && decisionOpen(&a, t) || t.WaitState != nil && t.WaitState.WaitingOn == "user" ||
		taskapp.OwnerActionHeld(t.Supervision.state(t)) || t.Supervision.parking() != nil
}
