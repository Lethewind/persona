package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/stallpolicy"
	taskprojection "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// stallCloseAfter is how long a stalled terminal Agent may go with no supervisor action or real progress before the
// manager stops it. Its task and retained session stay available for an explicit continuation.
func stallCloseAfter(expect int) time.Duration {
	return max(time.Hour, time.Duration(expect)*3*time.Minute)
}

// timeoutOwnedTerminal: a working session Persona may stop without touching an assistant, another tool or a runtime.
// PaneID is checked again at the stop boundary: ownership alone does not prove there is a terminal Agent to stop.
func timeoutOwnedTerminal(c proto.Session) bool {
	return c.SourceKind == "" && c.SourceInstanceID == "" && !c.Assistant && c.StartedByPersona && !c.Starting
}

// stalledSince is the later of supervisor action and the relevant activity. A spinning Agent's transcript movement is
// not progress: its no-progress stretch, not its latest sleep or poll, supplies the activity side of the clock.
func (s *Service) stalledSince(t Todo, c proto.Session, spinning bool) time.Time {
	at := time.Time{}
	if t.Supervision != nil && t.Supervision.State != reviewClosing {
		at = t.Supervision.UpdatedAt
	}
	if !spinning {
		at = stallpolicy.Later(at, taskprojection.LastSessionProgress(c))
	}
	b := &s.supervise.progress
	b.mu.Lock()
	if w := b.m[[2]string{c.MachineID, c.SessionID}]; w != nil {
		at = w.Latest(at, spinning)
	}
	b.mu.Unlock()
	return at
}

// stalledCloseDue says whether c is both stalled and past the closure threshold. Live background work, observable
// background progress, and supervisor handling of the current stall stretch prevent closure; merely moving a
// transcript never resets a spinning Agent's clock.
func (s *Service) stalledCloseDue(ctx context.Context, t Todo, c proto.Session, now time.Time) (time.Time, bool) {
	if t.Supervision == nil || c.State != proto.StateWorking || c.PendingInteractions > 0 {
		return time.Time{}, false
	}
	s.observeProgressForTask(t, c, now)
	if stallpolicy.Active(t.Supervision.QuietUntil, now) || taskprojection.AliveBackgroundWork(c, now) {
		return time.Time{}, false
	}
	npSig, spinning := s.noProgressSignal(t, c, now)
	moved := taskprojection.LastSessionProgress(c)
	silent := !moved.IsZero() && now.Sub(moved) >= stallAfter(t.Supervision.ExpectMinutes)
	if !spinning && !silent {
		return time.Time{}, false
	}
	if spinning {
		if handled, known := s.stalledHandled(ctx, t.ID, sigNoProgress, c.SessionID, npSig.Key); !known || handled {
			return time.Time{}, false
		}
	} else {
		if handled, known := s.stalledHandled(ctx, t.ID, sigStalled, c.SessionID, stalledSignalKey(c.SessionID, moved)); !known || handled {
			return time.Time{}, false
		}
	}
	since := s.stalledSince(t, c, spinning)
	return since, !since.IsZero() && now.Sub(since) >= stallCloseAfter(t.Supervision.ExpectMinutes)
}

// timeoutActivityAfter reports activity or supervisor handling that should cancel a recovered close. Polling during
// no_progress is still not progress and must not restart the wait after a transient stop failure; live background work,
// supervisor-handled stalls, silent-stall activity and real progress count.
func (s *Service) timeoutActivityAfter(ctx context.Context, t Todo, c proto.Session, intent, now time.Time) bool {
	s.observeProgressForTask(t, c, now)
	if taskprojection.AliveBackgroundWork(c, now) || s.lastProgressAt(c.MachineID, c.SessionID).After(intent) {
		return true
	}
	npSig, spinning := s.noProgressSignal(t, c, now)
	if spinning {
		handled, known := s.stalledHandled(ctx, t.ID, sigNoProgress, c.SessionID, npSig.Key)
		return !known || handled
	}
	moved := taskprojection.LastSessionProgress(c)
	if moved.After(intent) {
		return true
	}
	handled, known := s.stalledHandled(ctx, t.ID, sigStalled, c.SessionID, stalledSignalKey(c.SessionID, moved))
	return !known || handled
}

// closeStalledTask records timeout_closing before stopping every current terminal Agent of task. If a response or the
// final ledger write is lost, that durable intent completes only after the retained session is observed stopped.
// Runtime-owned sessions never enter this path and keep their ordinary stalled / no_progress reminders.
func (s *Service) closeStalledTask(ctx context.Context, task Todo, agents []proto.Session, now time.Time) {
	if task.Supervision == nil || task.DoneAt != nil {
		return
	}
	state := task.Supervision.state(task)
	switch state {
	case reviewPending, reviewNeedsUser, reviewUserCheck, reviewParked, reviewTimedOut:
		return
	}
	recovering := state == reviewClosing
	superseded := supersededAgents(task, agents)
	currentAgents := currentTaskAgents(agents, superseded)
	expected := 0
	for _, a := range task.Agents {
		if a.active() && !superseded[[2]string{a.MachineID, a.SessionID}] {
			expected++
		}
	}
	if expected == 0 || len(currentAgents) != expected {
		return // an unreachable or unlisted current Agent cannot be confirmed stopped
	}
	for _, c := range currentAgents {
		if !timeoutOwnedTerminal(c) || c.PendingInteractions > 0 {
			return
		}
		if recovering && stoppedAgent(c) {
			continue
		}
		if c.PaneID == "" || c.State != proto.StateWorking {
			return
		}
		if !recovering {
			if _, due := s.stalledCloseDue(ctx, task, c, now); !due {
				return
			}
		}
	}

	// Notify Inbox progress only after both todos.writing and supervise.writeMu are released (LIFO defer order).
	var progressEv taskapp.TerminalEvent
	defer func() {
		if progressEv.Valid() {
			s.notifyInboxTaskProgress(progressEv)
		}
	}()
	// A supervisor action or a link move must win over a stop already being recovered. Keep their writers out while
	// the current ledger and live rows are rechecked and the durable close intent is written.
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	s.supervise.writeMu.Lock()
	defer s.supervise.writeMu.Unlock()
	current, ok := s.todoNow(task.ID)
	if !ok || current.DoneAt != nil || current.Supervision == nil ||
		!current.Supervision.UpdatedAt.Equal(task.Supervision.UpdatedAt) || current.Supervision.state(current) != state {
		return
	}
	s.todos.mu.RLock()
	owned := true
	for _, a := range current.Agents {
		if a.active() && s.todos.activeBySession[[2]string{a.MachineID, a.SessionID}] != task.ID {
			owned = false
		}
	}
	s.todos.mu.RUnlock()
	if !owned {
		return
	}
	cancelClosing := func() {
		_, _, progressEv, _ = s.updateSupervisionGuardedLockedAtEvent(ctx, task.ID, now, nil, func(v *Supervision) bool {
			if v.State != reviewClosing {
				return false
			}
			v.State = ""
			if v.Round > 0 {
				v.State = reviewRework
			}
			return true
		}, nil)
	}
	if !recovering {
		updated, changed, ev, err := s.updateSupervisionGuardedLockedAtEvent(ctx, task.ID, now, nil, func(v *Supervision) bool {
			if v.State != task.Supervision.State || !v.UpdatedAt.Equal(task.Supervision.UpdatedAt) ||
				stallpolicy.Active(v.QuietUntil, now) {
				return false
			}
			v.State = reviewClosing
			return true
		}, nil)
		if err != nil {
			s.logf("task %s: record timeout intent: %v", task.ID, err)
			return
		}
		if !changed {
			return
		}
		if ev.Valid() {
			progressEv = ev
		}
		task.Supervision = &updated
	}
	for _, c := range currentAgents {
		live, ok := s.session(ctx, c.MachineID, c.SessionID)
		if !ok {
			return
		}
		if stoppedAgent(live) {
			continue
		}
		closing, ok := s.todoNow(task.ID)
		if !ok || closing.DoneAt != nil || closing.Supervision == nil || closing.Supervision.State != reviewClosing ||
			!closing.Supervision.UpdatedAt.Equal(task.Supervision.UpdatedAt) {
			return
		}
		if !timeoutOwnedTerminal(live) || live.PaneID == "" || live.State != proto.StateWorking || live.PendingInteractions > 0 ||
			stallpolicy.Active(closing.Supervision.QuietUntil, now) ||
			recovering && s.timeoutActivityAfter(ctx, current, live, task.Supervision.UpdatedAt, now) {
			cancelClosing()
			return
		}
		// An intent recorded during quiet needs a fresh timeout check even if the window expired
		// during downtime. The intent's timestamp is not supervisor action.
		if !recovering || stallpolicy.Active(current.Supervision.QuietUntil, current.Supervision.UpdatedAt) {
			if _, due := s.stalledCloseDue(ctx, current, live, now); !due {
				cancelClosing()
				return
			}
		}
		var result struct {
			Stopped bool `json:"stopped"`
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		// A working Agent cannot use retire=true: that form is deliberately for still Agents. Pass StopTimeout so the
		// node records supervision-timeout provenance (not a user stop) and allows the assistant to resume it.
		err := s.call(cctx, c.MachineID, deviceSessionStop, map[string]any{"session_id": c.SessionID, "stop_cause": proto.StopTimeout}, &result)
		cancel()
		if err != nil {
			s.logf("task %s: stalled stop: %v", task.ID, err)
			return // the call may have stopped the Agent: recover the durable intent before claiming anything
		}
		if !result.Stopped {
			latest, ok := s.session(ctx, c.MachineID, c.SessionID)
			if !ok || !stoppedAgent(latest) {
				return
			}
		}
	}
	if _, _, ev, err := s.updateSupervisionGuardedLockedAtEvent(ctx, task.ID, now, nil, func(v *Supervision) bool {
		if v.State != reviewClosing || !v.UpdatedAt.Equal(task.Supervision.UpdatedAt) {
			return false
		}
		v.State = reviewTimedOut
		v.Reviews = append(v.Reviews, TaskReview{At: now.UTC(), Verdict: reviewTimedOut, By: "system"})
		return true
	}, nil); err != nil {
		s.logf("task %s: record timeout: %v", task.ID, err)
	} else if ev.Valid() {
		progressEv = ev
	}
}

// continueTimedOut resumes the retained session through the same node call as the user's Resume. A plain send cannot
// restart a stopped Agent, and resume_automatic would wrongly apply the assistant-only stop-cause restriction to the
// user's explicit Continue. The node fills in the session's original launcher, transcript and workspace.
func (s *Service) continueTimedOut(ctx context.Context, task Todo) (json.RawMessage, error) {
	current, ok := s.todoNow(task.ID)
	if !ok || current.Supervision == nil || current.Supervision.state(current) != reviewTimedOut {
		return s.todoView(ctx, task.ID)
	}
	agents := s.taskAgents(ctx, current)
	byID := map[[2]string]proto.Session{}
	for _, c := range agents {
		if proto.UnrecoverableTurnErrorCode(c.TurnError) != "" || c.TurnErrorKind == proto.TurnErrorUnrecoverable ||
			c.TurnErrorCode == proto.TurnErrorCompactionSealed {
			return nil, i18n.Err("assistant-agents_work.conversation_invalid")
		}
		byID[[2]string{c.MachineID, c.SessionID}] = c
	}
	st, claimed := s.claimTaskStart(task.ID)
	if !claimed {
		return s.todoView(ctx, task.ID)
	}
	defer func() { s.endTaskStart(task.ID, st, proto.Session{}) }()
	for _, a := range current.Agents {
		if !a.active() {
			continue
		}
		if c, found := byID[[2]string{a.MachineID, a.SessionID}]; found && !stoppedAgent(c) {
			continue // already resumed through another path; its next turn also clears the timeout
		}
		m, ok := s.device(ctx, a.MachineID)
		if !ok || !m.Reachable {
			return nil, machineOffline(cmp.Or(m.Name, a.MachineID))
		}
		sctx, cancel := context.WithTimeout(ctx, agentStartTimeout)
		sctx = context.WithValue(sctx, placementTaskKey{}, task.ID)
		var prevDefs *assistantwire.LaunchDefaultsInput
		if prev, ok := s.resolvedLaunchFor(sctx, a.MachineID, a.SessionID); ok {
			d := prev.DefaultsInput()
			prevDefs = &d
		}
		// Original session resumes on its node even if no fresh launcher defaults are configured.
		resolved, err := s.models().ResolveTimeoutContinue(sctx, a.MachineID, task.ID, byID[[2]string{a.MachineID, a.SessionID}], prevDefs)
		if err != nil {
			cancel()
			return nil, err
		}
		_, err = s.startResolved(sctx, resolved, map[string]any{
			"resume_session_id": a.SessionID,
			"prompt":            continueText,
		}, launchCustodyMeta{Origin: "timeout_continue", TodoID: task.ID})
		cancel()
		if err != nil {
			return nil, fmt.Errorf("continue timed-out task in its original session: %w", err)
		}
	}
	if err := s.clearTimedOut(ctx, task.ID); err != nil {
		return nil, err
	}
	return s.todoView(ctx, task.ID)
}

func (s *Service) clearTimedOut(ctx context.Context, id string) error {
	_, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		if v.State != reviewTimedOut {
			return false
		}
		v.State = ""
		if v.Round > 0 {
			v.State = reviewRework
		}
		return true
	})
	return err
}
