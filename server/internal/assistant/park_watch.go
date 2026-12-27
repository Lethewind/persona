package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type parkWatch = db.ParkWatchCondition
type parkWatchObservation = db.ParkWatchObservation

var errInvalidWatchResult = parkwatch.ErrInvalidResult
var errWatchUnavailable = parkwatch.ErrUnavailable
var errParkWatchApprovalRequired = errors.New("watch requires approval")

type parkWatchStore interface {
	PutParkWatch(context.Context, db.ParkWatchRow) error
	ClaimParkWatches(context.Context, time.Time) ([]db.ParkWatchRow, error)
	FinishParkWatch(context.Context, db.ParkWatchRow) (bool, error)
	ParkWatchApproved(context.Context, string, string) (bool, error)
	ApproveParkWatch(context.Context, string, string, string, time.Time) error
	ControlParkWatch(context.Context, string, time.Time, bool, time.Time) (bool, error)
}

// readParkWatch validates a new admission before approval or parking.
func readParkWatch(w *parkWatch) error { return routinecheck.ValidateWatch(w) }

// parkWatchAsk is who asks to watch a command and why: the task it would park, the conversation or Agent that asked
// (Machine, Session; never its own reviewer), and what the watch waits for. Agent: an ordinary Agent reported the wait
// (report_to_supervisor); its task's supervisor reviews the command. Otherwise a supervising conversation parked the
// task (task_review) and the internal reviewer above it reviews the command.
type parkWatchAsk struct {
	Todo                 Todo
	Machine, Session     string
	Agent                bool
	Target, Wake, Reason string
	recheckOnApproval    bool
}

// parkWatchAutoApproveOn is assistant.park_watch_auto_approve: governed by the unified permission tier when set.
func parkWatchAutoApproveOn(v Settings) bool {
	return dispatchcap.EffectiveParkWatchAutoApprove(v.PermissionTier, v.ParkWatchAutoApprove)
}

// parkWatchAutoApproveKey is the settings catalog key used by the log messages below.
const parkWatchAutoApproveKey = settings.ParkWatchAutoApproveKey

// parkWatchAllowedBySetting applies the independent opt-in switch to both low and high risk, never to forbidden or an
// unknown risk. Callers reclassify immediately before this so a revoked operator allowlist cannot survive a restart.
func (s *Service) parkWatchAllowedBySetting(ctx context.Context, w *parkWatch) bool {
	if w == nil || w.Risk != "low" && w.Risk != "high" {
		return false
	}
	return parkWatchAutoApproveOn(s.settings(ctx))
}

// approveParkWatch applies the current watch policy. If approval is needed, it either signals an opted-in recheck
// or routes an approval card through the review flow in park_watch_route.go.
func (s *Service) approveParkWatch(ctx context.Context, ask parkWatchAsk, w *parkWatch) error {
	if w == nil {
		return errors.New("evidence.watch is required")
	}
	w.Risk, _ = parkwatch.FileRisk(w.Command, s.repositoryConfig)
	if w.Risk == "forbidden" {
		return errors.New("watch command refused: forbidden")
	}
	st, ok := s.store().(parkWatchStore)
	if !ok {
		return errors.New("watch requires durable storage")
	}
	if w.Risk == "low" {
		return s.preflightParkWatch(ctx, w)
	}
	if s.parkWatchAllowedBySetting(ctx, w) {
		s.logf("watch approval automatically allowed by %s: computer %s, command %q", parkWatchAutoApproveKey, w.Machine, clip(w.Command, 500))
		return s.preflightParkWatch(ctx, w)
	}
	approved, err := st.ParkWatchApproved(ctx, w.Machine, w.Command)
	if err != nil {
		return err
	}
	if approved || s.tryAutonomousParkWatch(ctx, ask, w) {
		return s.preflightParkWatch(ctx, w)
	}
	if ask.Session == "" {
		return errors.New("watch approval has no requester; not parked")
	}
	if ask.recheckOnApproval {
		return errParkWatchApprovalRequired
	}
	if ask.Machine == "" {
		ask.Machine = s.conversationMachine(ctx, ask.Session, "")
	}
	s.loadAskLater(ctx)
	// Who reviews it may start the background supervisor: known before the lock below, which only covers finding and
	// raising the card.
	scope := parkWatchScopeOwner
	if autonomy.ParkWatchReviewable(w.Command) {
		scope = parkWatchScopeReviewer
	}
	reviewer := s.parkWatchReviewer(ctx, ask)
	// Finding a pending card and raising a new one is one step: two asks of the same command never raise two cards.
	s.supervise.parkWatchAsking.Lock()
	defer s.supervise.parkWatchAsking.Unlock()
	s.questions.mu.Lock()
	pending, own := "", false
	for id, q := range s.questions.m {
		if !q.later || q.ix.ToolName != "park_watch" || !time.Now().Before(q.ix.ExpiresAt) {
			continue
		}
		var other parkWatchPermission
		if json.Unmarshal(q.ix.ToolInput, &other) == nil && other.Machine == w.Machine && other.Command == w.Command {
			mine := q.ix.SessionID == ask.Session && q.ix.MachineID == ask.Machine
			if pending == "" || mine {
				pending, own = id, mine
			}
		}
	}
	s.questions.mu.Unlock()
	if pending != "" {
		if !own {
			// Another task or conversation asked for the same command on the same computer: wait on its card, which only
			// its asker may withdraw.
			return fmt.Errorf("watch pending approval %s, asked for the same command on this computer elsewhere; not parked; retry after it is approved", pending)
		}
		return routinecheck.PendingWatchError(pending, ask.Agent)
	}
	input := parkWatchPermission{Machine: w.Machine, Command: w.Command}
	id := "ix_" + randomHex(6)
	now := time.Now().UTC()
	ix := proto.Interaction{ID: id, Kind: proto.IxPermission, ToolName: "park_watch", SessionTitle: "Persona", CreatedAt: now,
		ExpiresAt: now.Add(settingCardWait)}
	switch {
	case reviewer != "" && reviewer != ask.Session:
		input.Scope, input.Requester, input.Reviewer, input.TodoID = scope, ask.Session, reviewer, wireids.TodoID(ask.Todo.ID)
		ix.MachineID, ix.SessionID = ask.Machine, ask.Session
		ix.Summary = s.parkWatchSummary(ctx, ask, w, scope)
	case !ask.Agent:
		// No reviewer exists apart from the conversation that asked: the owner decides, as before reviewers.
		input.WhyOwner, input.TodoID = whyPriority, wireids.TodoID(ask.Todo.ID)
		ix.MachineID, ix.SessionID, ix.DecisionClass = ask.Machine, ask.Session, proto.DecisionDirection
		ix.Summary = s.parkWatchSummary(ctx, ask, w, "")
	default:
		return errors.New("watch approval has no reachable supervisor; not parked")
	}
	if ix.MachineID == "" {
		return errors.New("watch approval has no reachable supervisor; not parked")
	}
	ix.ToolInput, _ = json.Marshal(input)
	if _, err := s.askLaterStart(ctx, ix); err != nil {
		return fmt.Errorf("watch approval could not be published; not parked: %w", err)
	}
	s.logf("watch approval %s: asked by %s on computer %s, reviewer %q, scope %s", id, short(ask.Session), ix.MachineID, reviewer, input.Scope)
	return routinecheck.PendingWatchError(id, ask.Agent)
}

// runParkWatchCheck executes once through the same capability and node path as polling. It never runs on the hub.
func (s *Service) runParkWatchCheck(ctx context.Context, w *parkWatch) (proto.RoutineCheckResult, error) {
	if s.devs != nil {
		if err := routinecheck.RequireWatchCapabilities(w, s.logicalHistory().PhysicalDevices()); err != nil {
			return proto.RoutineCheckResult{}, err
		}
		return routinecheck.RunWatch(ctx, w, s.nodeCall)
	}
	return routinecheck.RunWatch(ctx, w, s.call)
}

// preflightParkWatch validates an available execution result before parking. Polling handles temporary failures.
func (s *Service) preflightParkWatch(ctx context.Context, w *parkWatch) error {
	result, err := s.runParkWatchCheck(ctx, w)
	return routinecheck.PreflightWatch(*w, result, err)
}

// approveParkWatchOrRecheck turns a validated watch into a timed external wait only when a new approval is needed.
func (s *Service) approveParkWatchOrRecheck(ctx context.Context, ask parkWatchAsk, p *Parked, source *string, target, until string) error {
	e := p.Evidence
	if e == nil || e.Watch == nil {
		if source != nil {
			return errors.New("recheck_url_if_approval_required requires a watch")
		}
		return nil
	}
	ask.Target, ask.Wake, ask.Reason = e.Target, e.Wake, p.Reason
	ask.recheckOnApproval = source != nil
	if err := s.approveParkWatch(ctx, ask, e.Watch); err != errParkWatchApprovalRequired {
		return err
	}
	url := strings.TrimSpace(*source)
	switch {
	case !parkwatch.SourceURL(url):
		return errors.New("recheck_url_if_approval_required requires the external job's HTTP(S) source URL")
	case strings.TrimSpace(target) == "":
		return errors.New("a scheduled recheck requires an explicit external job target")
	case strings.TrimSpace(until) == "" || !p.Until.After(time.Now()):
		return errors.New("a scheduled recheck requires an explicit future until")
	}
	e.Kind, e.URL, e.Watch, e.WatchFallback = parkExternalEvent, url, nil, assistantwire.WatchFallbackApprovalRequired
	return nil
}

// authorizeParkWatchExecution re-evaluates live watch execution policy (low risk, opt-in setting,
// exact grant, or live read-only autonomous gate check) without writing duplicate audit entries.
func (s *Service) authorizeParkWatchExecution(ctx context.Context, st parkWatchStore, t Todo, p *TaskReview, w *parkWatch) (bool, string, error) {
	settingAllowed := w.Risk != "low" && s.parkWatchAllowedBySetting(ctx, w)
	allowed, reason, err := autonomy.AuthorizeParkWatchExecution(ctx, w.Risk, w.Machine, w.Command, settingAllowed, st.ParkWatchApproved, func() (autonomy.TrustDecision, bool) {
		waitM, waitS, recordedBy := "", "", ""
		if p != nil && p.AgentWait != nil {
			waitM, waitS = p.AgentWait.Machine, p.AgentWait.Session
		}
		if p != nil && p.Evidence != nil {
			recordedBy = p.Evidence.RecordedBy
		}
		m, sid, ok := autonomy.ParseParkWatchRequester(waitM, waitS, recordedBy, func(session string) string {
			fallback := ""
			for _, a := range t.Agents {
				if a.SessionID == session && a.MachineID != "" {
					if a.active() {
						return a.MachineID
					}
					if fallback == "" {
						fallback = a.MachineID
					}
				}
			}
			return fallback
		})
		if !ok {
			return autonomy.TrustDecision{}, false
		}
		return s.autonomousCaller(ctx, firstNonEmpty(m, s.conversationMachine(ctx, sid, "")), sid), true
	})
	if allowed && settingAllowed {
		s.logf("task %s: watch execution automatically allowed by %s: computer %s, command %q", t.ID, parkWatchAutoApproveKey, w.Machine, clip(w.Command, 500))
	}
	return allowed, reason, err
}

// sweepParkWatches restores watches from the review ledger and reports whether it claimed a full batch.
func (s *Service) sweepParkWatches(ctx context.Context, now time.Time) bool {
	st, ok := s.store().(parkWatchStore)
	if !ok {
		return false
	}
	tasks := s.todosWhere(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil && t.Supervision.parking() != nil })
	for _, t := range tasks {
		p := t.Supervision.parking()
		if p.WatchStopped || p.Evidence == nil || p.Evidence.Kind != "watch" || p.Evidence.Watch == nil {
			continue
		}
		w := p.Evidence.Watch
		condition, _ := json.Marshal(w)
		if err := st.PutParkWatch(ctx, db.ParkWatchRow{TodoID: t.ID, ParkAt: p.At, Machine: w.Machine, Command: w.Command, Condition: condition, Until: p.Until, NextAt: now}); err != nil {
			s.logf("task %s: persist watch: %v", t.ID, err)
		}
	}
	rows, err := st.ClaimParkWatches(ctx, now)
	if err != nil {
		s.logf("claim parked watches: %v", err)
		return false
	}
	// Each node enforces its own hard cap. The pass is bounded by the caller's context.
	var jobs sync.WaitGroup
	for _, row := range rows {
		jobs.Go(func() { s.checkParkWatch(ctx, st, row, now) })
	}
	jobs.Wait()
	return len(rows) == db.ParkWatchClaimLimit
}

func (s *Service) checkParkWatch(ctx context.Context, st parkWatchStore, row db.ParkWatchRow, now time.Time) {
	t, ok := s.todoNow(row.TodoID)
	p := t.Supervision.parking()
	if !ok || t.DoneAt != nil || p == nil || p.WatchStopped || !routinecheck.SameWatchRound(p.At, row.ParkAt) || !now.Before(p.Until) {
		row.Stopped = true
		_, _ = st.FinishParkWatch(ctx, row)
		return
	}
	w, prev, configErr := routinecheck.DecodeStoredWatch(row.Condition, row.Observation)
	if configErr == nil {
		w.Risk, _ = parkwatch.FileRisk(w.Command, s.repositoryConfig)
		if w.Risk == "forbidden" {
			configErr = fmt.Errorf("%w: command is forbidden by the current policy; recreate the park with an allowed read-only command", errInvalidWatchResult)
		}
	}
	if row.WakeKey != "" {
		s.wakeParkWatch(ctx, row, prev)
		return
	}
	if configErr == nil {
		allowed, reason, authErr := s.authorizeParkWatchExecution(ctx, st, t, p, &w)
		if authErr != nil {
			s.logf("task %s: watch execution skipped (%s): %v", row.TodoID, reason, authErr)
			return
		}
		if !allowed {
			s.logf("task %s: watch execution skipped (%s): computer %s, command %q", row.TodoID, reason, w.Machine, clip(w.Command, 500))
			row.NextAt = time.Now().UTC().Add(time.Duration(max(60, w.Interval)) * time.Second)
			_, _ = st.FinishParkWatch(ctx, row)
			return
		}
	}
	var result proto.RoutineCheckResult
	runErr := configErr
	if configErr == nil {
		result, runErr = s.runParkWatchCheck(ctx, &w)
	}
	next := routinecheck.ObserveWatch(w, prev, result, runErr, time.Now().UTC())
	s.logf("task %s: watch observation park=%s checked=%s baseline=%t hit=%t failures=%d terminal=%t error=%q", row.TodoID,
		row.ParkAt.Format(time.RFC3339Nano), next.CheckedAt.Format(time.RFC3339Nano), next.Baseline != "", next.Hit, next.Failures, next.FailureTerminal, next.FailureMessage())
	interval := max(60, w.Interval)
	decision := routinecheck.DecideEpisode(next, prev, p.AgentWait != nil && p.AgentWait.Outcome == "")
	if decision.Alert() {
		next.FailureTold = true
	}
	if decision.FailedWait() || decision.TerminalStop() {
		row.Stopped = true
	}
	row.NextAt = time.Now().UTC().Add(time.Duration(interval) * time.Second)
	row.Observation, _ = json.Marshal(next)
	if decision.WakeKey() != "" && row.WakeKey == "" {
		row.WakeKey = decision.WakeKey()
	}
	if decision.FailedWait() {
		s.todos.writing.Lock()
		_, _, publishErr := s.updateSupervision(ctx, row.TodoID, func(v *Supervision) bool {
			p := v.parking()
			current, exists := s.todoNow(row.TodoID)
			if !exists || current.DoneAt != nil || p == nil || p.WatchStopped || !routinecheck.SameWatchRound(p.At, row.ParkAt) {
				return false
			}
			p.WatchObservation = &next
			p.WatchStopped = true
			p.ParkEndedAt = now.UTC()
			p.AgentWait.Outcome = agentWaitOutcomeFailed
			p.AgentWait.Failure = next.FailureMessage()
			return true
		})
		s.todos.writing.Unlock()
		if publishErr != nil {
			s.logf("task %s: publish failed AgentWait watch outcome; durable watch remains retryable: %v", row.TodoID, publishErr)
			return
		}
	}
	changed, err := st.FinishParkWatch(ctx, row)
	if err != nil || !changed {
		return
	}
	if decision.FailedWait() {
		s.startAgentWaitSweep(ctx, time.Now())
		return
	}
	s.todos.writing.Lock()
	_, _, publishErr := s.updateSupervision(ctx, row.TodoID, func(v *Supervision) bool {
		p := v.parking()
		current, exists := s.todoNow(row.TodoID)
		if !exists || current.DoneAt != nil || p == nil || p.WatchStopped || !routinecheck.SameWatchRound(p.At, row.ParkAt) {
			return false
		}
		p.WatchObservation = &next
		return true
	})
	s.todos.writing.Unlock()
	if publishErr != nil {
		s.logf("task %s: publish watch observation: %v", row.TodoID, publishErr)
	}
	if row.WakeKey != "" {
		s.wakeParkWatch(ctx, row, next)
	}
}

func (s *Service) wakeParkWatch(ctx context.Context, row db.ParkWatchRow, o parkWatchObservation) {
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	v, changed, err := s.updateSupervision(ctx, row.TodoID, func(v *Supervision) bool {
		p := v.parking()
		current, exists := s.todoNow(row.TodoID)
		if !exists || current.DoneAt != nil || p == nil || p.WatchStopped || !routinecheck.SameWatchRound(p.At, row.ParkAt) {
			return false
		}
		p.WatchObservation = &o
		v.State = reviewPending
		return true
	})
	if err != nil {
		s.logf("task %s: watch wake: %v", row.TodoID, err)
	}
	if changed {
		s.logf("task %s: watch requested review park=%s hit=%t failures=%d terminal=%t", row.TodoID, row.ParkAt.Format(time.RFC3339Nano), o.Hit, o.Failures, o.FailureTerminal)
		signal := superviseSignal{Todo: row.TodoID, Kind: sigReview, Key: reviewKey(&v), ParkWake: true}
		signal.Detail = routinecheck.FailureAlertDetail(o, 3, 600)
		s.signal(signal)
	}
}

// startParkWatchSweep never holds up supervision while a node is offline. A request during a running sweep is not
// dropped: that sweep goes round once more (parkwatch.SweepGate), at a now read after it took the request.
func (s *Service) startParkWatchSweep(ctx context.Context, now time.Time) {
	stopping := func() bool { return s.stopping.Load() || ctx.Err() != nil }
	if stopping() || !s.parkWatchSweep.Request() {
		return
	}
	go s.parkWatchSweep.Run(ctx, stopping, now, func() time.Time { return time.Now().UTC() }, s.sweepParkWatches)
}

type agentParkWatchRequest = assistantwire.AgentWatchRequest

func (s *Service) parkAgentWatch(ctx context.Context, t Todo, machine, session string, input agentParkWatchRequest, reason string, now time.Time) (string, error) {
	if t.DoneAt != nil || t.Supervision == nil || taskapp.OwnerDecisionHeld(t.Supervision.state(t)) {
		return "", errors.New("watch requires your open supervised task without a pending owner decision or owner verification")
	}
	evidence := &ParkEvidence{Kind: "watch", Target: input.Target, Wake: input.Wake, NextActor: nextActorExternal, Watch: &input.Condition}
	p, err := readPark(reason, input.Until, parkExternalEvent, evidence, now)
	if err != nil {
		return "", err
	}
	ask := parkWatchAsk{Todo: t, Machine: machine, Session: session, Agent: true, Target: p.Evidence.Target, Wake: p.Evidence.Wake, Reason: p.Reason}
	if err := s.approveParkWatch(ctx, ask, p.Evidence.Watch); err != nil {
		return "", err
	}
	var admissionErr error
	_, changed, err := s.updateSupervisionGuarded(ctx, t.ID, func(current Todo) bool {
		bound, ok := s.taskOf(ctx, machine, session)
		return ok && bound.ID == current.ID && current.DoneAt == nil && !taskapp.OwnerDecisionHeld(current.Supervision.state(current))
	}, func(v *Supervision) bool {
		var reading *parkWaitReading
		reading, admissionErr = v.nextParkReading(p, nil)
		if admissionErr != nil {
			return false
		}
		p.Count, p.waitReading = reading.Count, reading
		p.Evidence.RecordedBy = "agent:" + session
		v.Reviews = append(v.Reviews, TaskReview{At: now.UTC(), Verdict: reviewParked, Reason: p.Reason, Until: p.Until, WaitingOn: parkExternalEvent, Evidence: p.Evidence, Parks: reading.Count, WaitReading: reading})
		v.State = reviewParked
		return true
	})
	if err != nil {
		return "", err
	}
	if admissionErr != nil {
		return "", admissionErr
	}
	if !changed {
		return "", errors.New("task changed or consecutive parking limit reached")
	}
	return parkedAnswerForPolicy(t.ID, p, s.location(ctx), false), nil
}

type parkWatchPermission = assistantwire.WatchPermission

const (
	parkWatchScopeReviewer = routinecheck.WatchScopeReviewer
	parkWatchScopeOwner    = routinecheck.WatchScopeOwner
)

// recordParkWatchPermission keeps the approval of the exact computer and command: the owner's own allow, or the internal
// reviewer's allow of a read-only query. The reviewer is never the requester: the route refuses that answer
// (answerParkWatchCard, routedTo), and the binding says so too.
func (s *Service) recordParkWatchPermission(ctx context.Context, ix proto.Interaction, r proto.Resolution) error {
	if ix.ToolName != "park_watch" || ix.Kind != proto.IxPermission {
		return nil
	}
	var input parkWatchPermission
	if json.Unmarshal(ix.ToolInput, &input) != nil || input.Machine == "" || input.Command == "" {
		return errors.New("invalid watch approval binding")
	}
	if !r.UserAllowed() && !routinecheck.WatchReviewerAllowed(input, ix, r) {
		return nil
	}
	st, ok := s.store().(parkWatchStore)
	if !ok {
		return errors.New("watch approval requires durable storage")
	}
	return st.ApproveParkWatch(ctx, input.Machine, input.Command, ix.ID, time.Now().UTC())
}
