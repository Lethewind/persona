package assistant

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/dispatchlimit"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The settings book contains dispatches created before A2A. New dispatches
// retain the same start method and task card, and are tracked by the A2A row.
func (s *Service) dispatchTasks(ctx context.Context, ref a2aRef) ([]dispatchTask, bool, error) {
	tasks := s.dispatched(ctx)
	st, err := s.a2aStore()
	if err != nil {
		return tasks, false, nil
	}
	cfg := s.a2aConfig(ctx)
	if !s.a2aToolAllowed(ctx, cfg, ref) {
		return tasks, false, nil
	}
	caller := a2aSessionCaller(ref)
	rows, err := st.A2ADispatches(ctx, caller.Owner, ref.Machine, ref.Session, time.Now().Add(-dispatchKeep))
	if err != nil {
		return nil, false, err
	}
	child := false
	for _, row := range rows {
		task, err := decodeA2A(&row, nil)
		if err != nil {
			return nil, false, err
		}
		if task.Launch == nil {
			continue
		}
		if task.Target() == ref {
			child = true
		}
		if task.Owner == caller.Owner && s.a2aTaskVisible(ctx, cfg, caller, task) {
			tasks = append(tasks, dispatchTask{FromMachine: ref.Machine, FromSession: ref.Session, Machine: task.TargetMachine,
				Session: task.TargetSession, Cwd: cmp.Or(task.Launch.Worktree, task.Launch.CWD), Title: task.Launch.Title, At: task.Created, a2a: task})
		}
	}
	return tasks, child, nil
}

type dispatchA2AStart struct {
	store a2aStore
	task  *a2aTask
}

// admitDispatchA2A answers a retry by requestID with its task, or admits a new dispatch and records it: one within the
// caller's limits, to a computer that is online, which dispatchStartRefusal did not refuse (refused, worked out before
// the lock so that no launcher list is read under it).
func (s *Service) admitDispatchA2A(ctx context.Context, from a2aRef, target, requestID, prompt string, launch a2aLaunch, now time.Time, refused error, surface string) (*dispatchA2AStart, bool, error) {
	s.dispatch.admit.Lock()
	defer s.dispatch.admit.Unlock()
	digest := sha256.Sum256([]byte(prompt))
	launch.PromptHash = hex.EncodeToString(digest[:])
	if requestID != "" {
		if st, err := s.a2aStore(); err == nil {
			caller := a2aSessionCaller(from)
			row, err := decodeA2A(st.A2ARequest(ctx, caller.Owner, requestID))
			if row != nil || err != nil {
				cfg := s.a2aConfig(ctx)
				if !s.a2aToolAllowed(ctx, cfg, from) || row != nil && !s.a2aTaskEndpointAllowed(ctx, cfg, row.Target(), row) {
					return nil, false, errA2AUnavailable
				}
				launch.Dispatch, launch.Subagent = true, true
				row, err := a2aCheckRetry(row, err, a2aRef{Machine: target}, "", prompt, true, &launch)
				return &dispatchA2AStart{store: st, task: row}, true, err
			}
		}
	}
	if err := s.checkDispatchCapacity(ctx, from, now, surface); err != nil {
		return nil, false, err
	}
	if dev, ok := s.machineByName(ctx, target); !ok || !dev.Online && !dev.Reachable {
		return nil, false, fmt.Errorf("%s is offline; nothing was started", target)
	}
	if refused != nil {
		return nil, false, refused
	}
	effLauncher, effModel := launch.Launcher, launch.Model
	if launch.Resolved != nil {
		effLauncher, effModel = cmp.Or(launch.Resolved.LegacyLauncher, effLauncher), cmp.Or(launch.Resolved.EffectiveModel(), effModel)
	}
	callerTodo := ""
	if from.Session != "" {
		if t, ok := s.taskOf(ctx, from.Machine, from.Session); ok {
			callerTodo = t.ID
		}
	}
	if err := checkStopLossStart(s, ctx, callerTodo, target, effLauncher, effModel); err != nil {
		return nil, false, err
	}
	taskID := randomHex(16)
	if err := budgetRuntime(s).ReserveDispatch(ctx, from.Machine, from.Session, taskID); err != nil {
		return nil, false, err
	}
	return s.prepareDispatchA2A(ctx, from, target, requestID, taskID, prompt, launch)
}

func (s *Service) checkDispatchCapacity(ctx context.Context, from a2aRef, now time.Time, surface string) error {
	tasks, child, err := s.dispatchTasks(ctx, from)
	if err != nil {
		return err
	}
	limit, _ := s.dispatchLimit(ctx)
	active := 0
	for _, task := range tasks {
		child = child || task.Machine == from.Machine && task.Session == from.Session
		if task.FromMachine != from.Machine || task.FromSession != from.Session {
			continue
		}
		if task.a2a != nil && !relaypriority.A2ATerminal(task.a2a.State) || task.a2a == nil && s.dispatchWorking(ctx, task, now) {
			active++
		}
	}
	if child {
		return errors.New("you are a task another agent handed to this computer: do the work here (your own in-session " +
			"subagents are fine), a dispatched task does not dispatch; nothing was started")
	}
	if active >= limit {
		return errors.New(dispatchlimit.Message(active, limit, surface))
	}
	return nil
}

// dispatchLimit resolves the configured per-conversation cap and the fleet-headroom basis. The
// fleet total counts only reachable, non-dedicated computers that pass the existing hard lines.
func (s *Service) dispatchLimit(ctx context.Context) (int, string) {
	configured := s.hello(ctx).Agents.Dispatch.Limit()
	cfg := s.admissionSettings(ctx)
	if admissionline.DynamicSlotsMode(cfg) != admissionline.DynamicSlotsOn {
		return dispatchlimit.AdvertisedHeadroom(configured, 0)
	}
	free := 0
	for _, c := range s.rankedAdmissionCandidates(ctx, "", func(d Device) bool {
		return !s.isHubDevice(ctx, d) && len(admissionline.DedicatedCapabilitiesFor(cfg, d.ID, s.canonical)) == 0
	}) {
		free += c.score.FreeSlots()
	}
	return dispatchlimit.AdvertisedHeadroom(configured, free)
}

func (s *Service) prepareDispatchA2A(ctx context.Context, from a2aRef, target, requestID, taskID, prompt string, launch a2aLaunch) (*dispatchA2AStart, bool, error) {
	st, err := s.a2aStore()
	if err != nil {
		// Managers without the A2A store retain the legacy dispatch path.
		return nil, false, nil
	}
	caller := a2aSessionCaller(from)
	to := a2aRef{target, newStartSessionID()}
	cfg := s.a2aConfig(ctx)
	if !s.a2aToolAllowed(ctx, cfg, from) || !s.a2aEndpointAllowed(ctx, cfg, to, true) {
		return nil, false, errA2AUnavailable
	}
	if requestID == "" {
		requestID = randomHex(16)
	}
	if !relaypriority.ValidA2AID(requestID) {
		return nil, false, errA2AInvalid
	}
	launch.Dispatch, launch.Pending, launch.Subagent = true, true, true
	now := time.Now().UTC()
	ct := s.autonomyEngine().PropagateTaint(ctx, s.canonical(from.Machine), from.Session, nil, prompt, nil, "", true, now)
	task := &a2aTask{
		A2ARow: db.A2ARow{ID: cmp.Or(taskID, randomHex(16)), Owner: caller.Owner, Request: requestID, Context: randomHex(16),
			TargetMachine: to.Machine, TargetSession: to.Session, SourceMachine: from.Machine, SourceSession: from.Session},
		TaskBody: a2aBody{Wake: true, Launch: &launch, ContentTaint: ct},
	}
	task.Append(a2aEvent{ID: requestID, Kind: "message", Text: relaypriority.CleanText(prompt), State: a2aSubmitted, Delivery: a2aSending, Attempted: now})
	task.Body, err = json.Marshal(task.TaskBody)
	if err != nil {
		return nil, false, err
	}
	row, err := decodeA2A(st.A2ACreate(ctx, task.A2ARow))
	row, err = a2aCheckRetry(row, err, to, "", prompt, true, &launch)
	if err != nil {
		return nil, false, err
	}
	s.recordA2ASubagent(row)
	return &dispatchA2AStart{store: st, task: row}, row.ID != task.ID, nil
}

func (s *Service) finishDispatchA2A(ctx context.Context, start *dispatchA2AStart, session proto.Session, attempted bool, launchErr error) {
	if start == nil {
		return
	}
	defer s.a2aSignal()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if attempted && (startResultUnknown(launchErr) || sendUnknown(launchErr) || launchErr == nil && session.SessionID == "") {
		if err := s.a2aReceipt(ctx, start.store, start.task.ID, 1, a2aUncertain); err != nil {
			s.logf("dispatch A2A %s: %v", start.task.ID, err)
		}
		return
	}
	why := session.StartError // a definite failure's reason, on the A2A task as the caller was told it
	if launchErr != nil {
		why = launchErr.Error()
	}
	for range 5 {
		task, err := decodeA2A(start.store.A2AGet(ctx, start.task.ID))
		if err == nil && task != nil && task.Launch.Pending {
			err = s.a2aLaunched(ctx, start.store, task, session, launchErr != nil || session.StartError != "", why)
		}
		if errors.Is(err, errA2AConflict) {
			continue
		}
		if err != nil {
			s.logf("dispatch A2A %s: %v", start.task.ID, err)
		}
		return
	}
}

func dispatchA2AStatus(t *a2aTask) string {
	return dispatchlimit.A2AStatus(t.State, t.Disconnected, relaypriority.A2ATerminal(t.State))
}

func dispatchA2AResult(task *a2aTask, head string) string {
	latest := ""
	for i := len(task.Events) - 1; i >= 0; i-- {
		if e := task.Events[i]; e.Kind == "status" && e.State == task.State && e.Text != "" {
			latest = e.Text
			break
		}
	}
	return dispatchlimit.A2AResult(task.ID, task.State, task.Events[0].Delivery, latest, head)
}

func (s *Service) readDispatchA2A(ctx context.Context, from a2aRef, task *a2aTask, wait time.Duration) (string, error) {
	st, err := s.a2aStore()
	if err != nil {
		return "", err
	}
	c := a2aSessionCaller(from)
	cfg := s.a2aConfig(ctx)
	deadline := time.Now().Add(wait)
	for dispatchA2AStatus(task) == "working" && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(min(dispatchPoll, time.Until(deadline))):
		}
		task, err = s.a2aGet(ctx, st, cfg, c, task.ID)
		if err != nil {
			return "", err
		}
	}
	name := task.TargetMachine
	if m, ok := s.machineByName(ctx, name); ok {
		name = m.Name
	}
	return dispatchA2AResult(task, fmt.Sprintf("Task %s on %s (%s): %s.", task.TargetSession,
		name, cmp.Or(task.Launch.Worktree, task.Launch.CWD), dispatchA2AStatus(task))), nil
}
