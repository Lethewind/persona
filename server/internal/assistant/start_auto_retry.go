package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

type launchAttemptedKey struct{}

var startAutoRetryBackoff = []time.Duration{15 * time.Second, 45 * time.Second, 120 * time.Second}

const startAutoRetryReasonsKept = 5

func autoRetryableStart(err error) bool {
	if err == nil || workflowbudget.IsPaused(err) || stoploss.IsBlocked(err) {
		return false
	}
	wsCode, wsReason := "", ""
	if p, ok := errors.AsType[*taskworkspace.Problem](err); ok {
		wsCode, wsReason = p.Code, p.Reason
	}
	_, b := errors.AsType[*todoStartBlocked](err)
	_, d := errors.AsType[*errDuplicateQueuedStart](err)
	_, q := errors.AsType[*gatewayQuotaWaitError](err)
	_, qs := errors.AsType[*gatewayQueueStateError](err)
	_, ws := errors.AsType[*workspaceBusyQueueError](err)
	_, rb := errors.AsType[*requestBlocked](err)
	_, msg := errors.AsType[*i18n.Message](err)
	return startfailure.AutoRetryable(err, b || d || q || qs || ws || rb || isAdmissionDenied(err) || errors.Is(err, errGatewayTaskHandled),
		models.StartRefused(err) || models.StartStalled(err) || launcherSpecificFailure(err),
		msg && !errors.Is(err, errMachineOffline),
		taskapp.TransientStartErr(err) || models.StartWaitEnded(err) || errors.Is(err, errMachineOffline) || errors.Is(err, apierr.ErrOffline), wsCode, wsReason)
}

type startAutoRetries struct {
	Count   int       `json:"count"`
	Reasons []string  `json:"reasons,omitempty"`
	At      time.Time `json:"at"`
}

func (s *Service) noteStartAutoRetry(ctx context.Context, id string, n int, err error) {
	s.updateStuckLedger(ctx, func(doc *stuckLedger) bool {
		if doc.Retries == nil {
			doc.Retries = map[string]*startAutoRetries{}
		}
		if doc.Retries[id] == nil {
			doc.Retries[id] = &startAutoRetries{}
		}
		r := doc.Retries[id]
		r.Count, r.At, r.Reasons = n, time.Now().UTC(), startfailure.AppendAutoRetryReason(r.Reasons, clip(oneLine(err.Error()), 200), startAutoRetryReasonsKept)
		return true
	})
}

func (s *Service) startAutoRetriesOf(ctx context.Context, id string) (out *startAutoRetries) {
	s.readStuckLedger(ctx, func(doc *stuckLedger) {
		if r := doc.Retries[id]; r != nil {
			cp := *r
			cp.Reasons = append([]string(nil), r.Reasons...)
			out = &cp
		}
	})
	return out
}

func (s *Service) autoRetryStillWanted(id string) bool {
	t, ok := s.todoNow(id)
	return ok && t.DoneAt == nil && !t.Cancelled() && len(activeTodoAgents(t)) == 0
}

func liveWorkspaceSession(c proto.Session) bool {
	return startfailure.LiveWorkspaceSession(c, switchStopped(c))
}

func (s *Service) queryStartOpStatus(ctx context.Context, machineID, opID string) (proto.StartStatus, bool) {
	if machineID == "" || strings.TrimSpace(opID) == "" {
		return proto.StartStatus{}, false
	}
	qctx, cancel := context.WithTimeout(ctx, agentStartListTimeout)
	defer cancel()
	var st proto.StartStatus
	return st, s.call(qctx, machineID, proto.MethodStartStatus, proto.StartStatusParams{OpID: proto.StartOpID(opID)}, &st) == nil && st.State != ""
}

func (t PlanTask) dedicatedWorkspaceDir() (string, bool) {
	p, cr := "", false
	if t.WorkspaceResolved != nil {
		p, cr = t.WorkspaceResolved.Path, t.WorkspaceResolved.Created || t.WorkspaceResolved.Reused
	}
	return startfailure.DedicatedWorkspaceDir(t.Cwd, t.WorkspaceResolved != nil, p, t.usesPreparedWorkspace(),
		t.Workspace != nil && (t.Workspace.Mode == workspaceNew || t.Workspace.Mode == workspaceScratch), cr)
}

func (t PlanTask) workspaceErrorStage() string {
	if t.WorkspaceError != nil {
		return t.WorkspaceError.Stage
	}
	return ""
}

func (s *Service) findLateWorkspaceSessions(ctx context.Context, m Device, t PlanTask, list []proto.Session, linked map[string]bool) []proto.Session {
	wsDir, dedicated := t.dedicatedWorkspaceDir()
	matchDir, ok := startfailure.CanFindLateWorkspaceSessions(t.workspaceErrorStage(), t.preStartSessionIDs != nil, t.startAttemptAt, t.Cwd, wsDir, dedicated)
	if !ok {
		return nil
	}
	dirKey, launcher := s.taskDirKey(ctx, m.ID), s.models().StartLauncher(ctx, t.Launcher)
	return startfailure.FilterLateWorkspaceSessions(list, t.TodoID, linked, t.preStartSessionIDs, t.startAttemptAt,
		dedicated, launcher, s.models().LauncherAgent(ctx, m.ID, launcher), func(c proto.Session) bool {
			return liveWorkspaceSession(c) && sessionMatchesTaskDir(dirKey, c, matchDir)
		})
}

func (s *Service) checkStartStatus(ctx context.Context, machineID, todoID string, st proto.StartStatus) (string, bool, bool) {
	return startfailure.CheckStartStatus(todoID, st,
		func() (map[string]bool, bool) { return s.knownTodoSessionIDs(ctx, machineID) },
		func(id string) proto.Session { sess, _ := s.session(ctx, machineID, id); return sess })
}

func (s *Service) startedMeanwhile(ctx context.Context, t PlanTask) (string, string, bool, bool, bool) {
	m, ok := s.machineByName(ctx, t.Machine)
	if !ok {
		return "", "", false, false, false
	}
	sid, found, pending, listed := startfailure.ReconcileUnkeyedStart(t.TodoID, cmp.Or(t.StartOpID, t.HandoffID),
		func(opID string) (proto.StartStatus, bool) { return s.queryStartOpStatus(ctx, m.ID, opID) },
		func(st proto.StartStatus) (string, bool, bool) { return s.checkStartStatus(ctx, m.ID, t.TodoID, st) },
		func() ([]proto.Session, map[string]bool, bool) {
			list, err := s.sessions(ctx, m.ID)
			linked, ok := s.knownTodoSessionIDs(ctx, m.ID)
			return list, linked, err == nil && ok
		},
		func(list []proto.Session, linked map[string]bool) []proto.Session {
			return s.findLateWorkspaceSessions(ctx, m, t, list, linked)
		})
	return m.ID, sid, found, pending, listed
}

func (s *Service) adoptReconciled(ctx context.Context, t *PlanTask, m, session string) (string, string, error) {
	if t.Placement == nil {
		t.Placement = newPlacement(m, "enforce")
		t.Placement.TaskID = t.TodoID
	}
	t.Placement.markChosen(m, session)
	s.savePlacement(context.WithoutCancel(ctx), t.Placement)
	return m, session, nil
}

func (t PlanTask) verifiableAttemptLauncher() string {
	al, dl, rl, rr := "", "", "", ""
	if t.startAttempt != nil {
		al = t.startAttempt.Launcher
	}
	if t.Dispatch != nil {
		dl = t.Dispatch.Launcher
	}
	if t.Resolved != nil {
		rl, rr = t.Resolved.LegacyLauncher, t.Resolved.Runtime
	}
	return startfailure.LegacyAttemptLauncher(al, t.Launcher, dl, rl, rr)
}

func (s *Service) reconcileKeyedOutcome(ctx context.Context, t *PlanTask, fallbackErr error, adoptPlacement bool) (string, string, error) {
	if t.startAttempt == nil {
		return "", "", fallbackErr
	}
	superseded := func() bool { return s.startAttemptSuperseded(ctx, t.planID, t.planIndex, *t) }
	return startfailure.ReconcileKeyedAttempt(ctx, fallbackErr, superseded,
		func() (proto.StartStatus, error) {
			return s.keyedStartStatus(ctx, t.startAttempt.Machine, t.startAttempt.Key)
		},
		func(st proto.StartStatus) (string, bool, bool) {
			return s.checkStartStatus(ctx, t.startAttempt.Machine, t.TodoID, st)
		},
		func(session string) (string, string, error) {
			if sess, ok := s.session(ctx, t.startAttempt.Machine, session); ok {
				if err := s.checkStartedPermission(ctx, t, t.startAttempt.Machine, sess, true); err != nil {
					return t.startAttempt.Machine, session, err
				}
				t.startedAgent, t.NativePermission = sess.Agent, sess.PermissionMode
			}
			if adoptPlacement {
				return s.adoptReconciled(ctx, t, t.startAttempt.Machine, session)
			}
			return t.startAttempt.Machine, session, nil
		})
}

func (s *Service) reconcileUnconfirmedAttempt(ctx context.Context, t *PlanTask, mid, sid string, err error) (string, string, error) {
	if !startfailure.ShouldReconcileUnconfirmed(err, t.startAttempt != nil, unconfirmedStartFailure(err), s.autoRetryStillWanted(t.TodoID)) {
		return mid, sid, err
	}
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), t.planStartTimeout())
	defer rcancel()
	return s.reconcileKeyedOutcome(rctx, t, err, true)
}

func (s *Service) autoRetryStart(ctx context.Context, t *PlanTask, retry bool, mid, sid string, err error, cancels *[]context.CancelFunc) (context.Context, string, string, error) {
	if t.startWithoutReplay() {
		return ctx, mid, sid, err
	}
	var dispatched int
	ctx, mid, sid, err, dispatched = startfailure.RunAutoRetry(ctx, mid, sid, err, cancels,
		startfailure.SelectRetryBackoff(s.startAutoRetry, startAutoRetryBackoff), autoRetryableStart,
		func(wctx context.Context, werr error, base, capWait time.Duration) bool {
			return modelretry.WaitRetry(wctx, s.runCtx(), s.models().StartRetryWait(wctx, t.Machine, t.Launcher, t.Model, t.TodoID, werr.Error(), base, capWait, s.triageCfg(wctx), time.Now()))
		},
		func() bool { return s.autoRetryStillWanted(t.TodoID) },
		func() bool { return t.startAttempt != nil },
		definiteRecordedStartFailure, unconfirmedStartFailure,
		func(rctx context.Context) error { return s.clearRecordedStartAttempt(rctx, t) },
		func(rctx context.Context, rerr error) (string, string, error) {
			return s.reconcileKeyedOutcome(rctx, t, rerr, true)
		},
		func(rctx context.Context, rerr error) (string, string, bool, bool) {
			return startfailure.RunLegacyAutoRetryCheck(
				startfailure.LaunchCouldHaveStarted(t.StartOpID, t.HandoffID, t.startAttemptAt, t.preStartSessionIDs != nil, t.workspaceErrorStage()),
				unconfirmedStartFailure(rerr), t.StartOpID != "",
				func() (string, string, bool, bool, bool) { return s.startedMeanwhile(rctx, *t) },
				func(m, session string) (string, string, error) { return s.adoptReconciled(rctx, t, m, session) })
		},
		func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.WithoutCancel(ctx), t.planStartTimeout())
		},
		func(rctx context.Context) (string, string, bool, error) {
			prev := t.launchAttempted
			return startfailure.TrackLaunchDispatch(prev, func(sent *atomic.Bool) (string, string, error) {
				t.launchAttempted, t.autoRetrying = sent, true
				defer func() { t.autoRetrying, t.launchAttempted = false, prev }()
				return s.startTaskAgent(rctx, t, retry)
			})
		},
		func(rctx context.Context, n int, prevErr error) {
			s.noteStartAutoRetry(context.WithoutCancel(rctx), t.TodoID, n, prevErr)
		})
	if dispatched > 0 {
		if r := s.startAutoRetriesOf(context.WithoutCancel(ctx), t.TodoID); r != nil {
			t.noteWhy(i18n.T(s.lang(ctx), "assistant-tasks.start_auto_retried", i18n.Args{"count": fmt.Sprint(dispatched), "reason": startfailure.LastAutoRetryReason(r.Reasons)}))
		}
	}
	return ctx, mid, sid, err
}

type planTaskSettlementStore interface {
	FailTodoForPlanTask(context.Context, string, string, time.Time, string, int, string, ...*db.TodoRun) (*db.TodoRow, error)
	LinkTodoAgentForPlanTask(context.Context, string, string, string, string, string, string, string, string, string, bool, time.Time, string, int, string, ...*db.TodoRun) ([]string, error)
}

// withTodoWritePlanLock locks todos.writing before planEdits to match authorizeTaskTerminal and DB lock order.
func (s *Service) withTodoWritePlanLock(planID string, lock func() error, fn func()) error {
	if lock != nil {
		if err := lock(); err != nil {
			return err
		}
	} else {
		s.todos.writing.Lock()
	}
	defer s.todos.writing.Unlock()
	if planID != "" {
		s.tasks.planEdits.acquire(planID)
		defer s.tasks.planEdits.release(planID)
	}
	fn()
	return nil
}

func (s *Service) failStartAttempt(ctx context.Context, planID string, i int, t PlanTask, reason string) (bool, error) {
	var superseded bool
	var storeFail func(time.Time) (*db.TodoRow, error)
	if fs, ok := s.store().(planTaskSettlementStore); ok && planID != "" {
		storeFail = func(now time.Time) (*db.TodoRow, error) {
			return fs.FailTodoForPlanTask(ctx, t.TodoID, reason, now, planID, i, t.startAttempt.KeyString(), t.run)
		}
	}
	_, err := s.failTodoWithPlan(ctx, planID, t.TodoID, reason, func(Todo) bool {
		superseded = storeFail == nil && s.startAttemptSuperseded(ctx, planID, i, t)
		return !superseded
	}, storeFail, t.run)
	return startfailure.NormalizeSupersededFailure(superseded, err, db.ErrStartAttemptSuperseded)
}

func patchSettlementTask(s *Service, ctx context.Context, planID string, i int, t PlanTask, what string, edit func(*PlanTask)) {
	write, stop := context.WithTimeout(context.WithoutCancel(ctx), taskFailTimeout)
	defer stop()
	if err := s.patchPlanTask(write, planID, i, func(pt *PlanTask) {
		if sameStartSettlement(*pt, t) {
			edit(pt)
		}
	}); err != nil {
		s.logf("task %s: %s: %v", t.TodoID, what, err)
	}
}

func (s *Service) clearSettlementQueue(ctx context.Context, planID string, i int, t PlanTask) {
	if err := s.patchPlanTask(ctx, planID, i, func(pt *PlanTask) {
		if sameStartSettlement(*pt, t) && pt.Queue != nil {
			pt.Queue = nil
		}
	}); err != nil {
		s.logf("task %s: admission queue: clear past the gate: %v", t.TodoID, err)
	}
}
func autoRetrySummary(r *startAutoRetries) string {
	if r == nil {
		return ""
	}
	return startfailure.AutoRetrySummary(r.Count, r.Reasons)
}
func sameStartSettlement(pt, t PlanTask) bool {
	return startfailure.SameStartSettlement(pt.TodoID, t.TodoID, pt.run, t.run, pt.startAttempt.KeyString(), t.startAttempt.KeyString())
}

func (s *Service) startAttemptSuperseded(ctx context.Context, planID string, i int, t PlanTask) bool {
	if planID == "" {
		return false
	}
	if p, err := s.loadPlan(ctx, planID); err != nil {
		return errors.Is(err, errPlanNotFound) && t.startAttempt != nil
	} else {
		return i < 0 || i >= len(p.Tasks) || !sameStartSettlement(p.Tasks[i], t)
	}
}

func (s *Service) clearRecordedStartAttempt(ctx context.Context, t *PlanTask) error {
	if t == nil || t.startAttempt == nil {
		return nil
	}
	key := t.startAttempt.Key
	if t.planID != "" {
		changed, err := s.patchPlanTaskOptsChecked(ctx, t.planID, t.planIndex, nil, func(pt *PlanTask) error {
			if pt.TodoID != t.TodoID || pt.startAttempt == nil || pt.startAttempt.Key != key {
				return startfailure.ErrAttemptSuperseded
			}
			pt.StartOpID, pt.startAttempt = "", nil
			return nil
		})
		if cerr := startfailure.ClearAttemptCheck(changed, err); cerr != nil {
			s.logf("task %s: recorded start attempt %s not cleared (changed=%v err=%v)", t.TodoID, key, changed, err)
			return cerr
		}
	}
	t.StartOpID, t.startAttempt = "", nil
	return nil
}
