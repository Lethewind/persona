package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistant/task/background"
	"github.com/nwverse/persona/server/internal/proto"
)

// Circuit breaker and backoff for the background supervisor (#12650). The state and its rules live in
// assistant/task/background; these Service methods gather the task, session and settings facts the rules need.

// backgroundRoundDelivered records that a supervision digest was delivered to the background supervisor.
func (s *Service) backgroundRoundDelivered(ctx context.Context, to string, msg relayMsg, now time.Time) {
	if msg.Tool != superviseTool || !s.isBackground(ctx, to) {
		return
	}
	end, _ := ctx.Value(backgroundDeliveryKey{relayMsgID(to, msg)}).(supervisionEnd)
	if end.caller.MachineID == "" {
		end.caller.MachineID = s.directionMachineNow(ctx, to)
	}
	end.caller.SessionID = cmp.Or(end.caller.SessionID, to)
	end.key = to
	signals, _ := decodeDigestSignals(msg.Signals)
	snapshots := map[string]background.Snapshot{}
	for _, g := range signals {
		if g.Kind != sigAllStopped || g.Todo == "" {
			continue
		}
		snap := background.NewSnapshot(g.Key, false, "", 0, time.Time{})
		if t, ok := s.todoNow(g.Todo); ok {
			state, reviews, updated := "", 0, time.Time{}
			if t.Supervision != nil {
				state = t.Supervision.state(t)
				reviews = len(t.Supervision.Reviews)
				updated = t.Supervision.UpdatedAt
			}
			snap = background.NewSnapshot(g.Key, t.DoneAt != nil, state, reviews, updated)
		}
		snapshots[g.Todo] = snap
	}
	delivery := background.NewDelivery(end.caller.SessionID, end.hold.receipt, msg.DeliveryQueued, end.hold.active,
		func(ctx context.Context, now time.Time) { s.recheckBackgroundRound(ctx, end, now) })
	s.background.DeliverRound(now, snapshots, delivery)
}

// noteAssistantDenied trips the breaker when the current background supervisor or one of its verified round forks
// hits assistant_denied.
func (s *Service) noteAssistantDenied(ctx context.Context, machine, session, tool string) {
	cfg := s.settings(ctx)
	if cfg.BackgroundSupervisor == "" || session == "" || session == cfg.Main || s.supervisionRoleOf(ctx, session).IsLeader() {
		return
	}
	bgMachine := cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID)
	if machine != "" && bgMachine != "" && !s.sameMachine(machine, bgMachine) {
		return
	}
	if session != cfg.BackgroundSupervisor {
		if _, ok := s.backgroundForkBase(ctx, machine, session); !ok {
			return
		}
	}
	if sess, known := s.nodeSession(machine, session); known && sess.PaneID != "" {
		return
	}
	s.background.Denied(time.Now, tool, short(session), backgroundHost{s})
}

// noteBackgroundToolProgress records the receipt of a tool call that started at ref and made progress.
func (s *Service) noteBackgroundToolProgress(ctx context.Context, ref background.RoundRef, call ToolCall) {
	var a struct {
		TodoID    string `json:"todo_id"`
		Machine   string `json:"machine"`
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(call.Arguments, &a)
	todoID := a.TodoID
	if todoID == "" && call.Name == "agent_send" && a.SessionID != "" {
		if m, ok := s.machineByName(ctx, a.Machine); ok {
			todoID = s.activeTodoOf(m.ID, a.SessionID)
		} else if a.Machine != "" {
			todoID = s.activeTodoOf(a.Machine, a.SessionID)
		}
	}
	s.background.Progress(ref, call.Name, todoID)
}

// resetBackgroundBreakerForTodo clears per-task breaker state when the task makes real progress.
func (s *Service) resetBackgroundBreakerForTodo(todoID string) {
	s.background.ResetTodo(todoID)
}

// An observed end needs a receipt, even when its session is still current.
func (s *Service) backgroundRoundTurnEnded(ctx context.Context, sid string, now time.Time) {
	end, observed := ctx.Value(supervisionEndKey{}).(supervisionEnd)
	if observed && end.hold.receipt == nil || !observed && !s.isBackgroundSession(ctx, sid) {
		return
	}
	s.background.TurnEnded(now, backgroundHost{s}, sid, end.hold.receipt, end.interrupted)
}

// Idle alone is insufficient. Verify the original input on the receiving session.
func (s *Service) recheckBackgroundRound(ctx context.Context, end supervisionEnd, now time.Time) {
	owner := end.caller
	c, ok := s.session(ctx, owner.MachineID, owner.SessionID)
	if !ok || c.Starting || s.isPlaceholderBackground(owner.MachineID, c) || c.Status != proto.StatusIdle && c.Status != proto.StatusDone ||
		len(proto.WaitingQueued(c)) != 0 || backgroundRunning(c) {
		return
	}
	id, kind := s.supervisionInput(ctx, owner.MachineID, owner.SessionID, &c, now)
	if kind != supervisepure.RelayInput || id != end.hold.RelayID {
		return
	}
	hold, err := s.takeSupervisionHold(ctx, end, now)
	if hold.receipt != nil && (err == nil || hold.commit != nil) {
		end.hold = hold
		end.resolved(func(done supervisionEnd) {
			s.backgroundRoundTurnEnded(context.WithValue(ctx, supervisionEndKey{}, done), owner.SessionID, now)
		})
	}
}

// applyBackgroundBreaker decides whether a signal routed to the background supervisor may wake it now, fall back
// once to the main conversation, or be suppressed during backoff.
func (s *Service) applyBackgroundBreaker(ctx context.Context, here Settings, to string, g superviseSignal, now time.Time) (string, superviseSignal) {
	if to == "" || to != here.BackgroundSupervisor || to == here.Main {
		return to, g
	}
	independent := s.independentFollowup(here, g)
	s.background.RecheckActive(ctx, now)
	decision := s.background.DecideWake(now, to, g.Todo, g.Kind, here.Main, independent, backgroundHost{s})
	if until := decision.HeldUntil(); !until.IsZero() {
		g.hold, g.NotBefore = g.hold.DeferUntil(until, g.NotBefore)
	}
	if decision.Fallback() != nil {
		// Only the fallback rewrites the signal's recipient; pass-through and suppression keep g.To so the dedup key is stable.
		g.To = decision.To()
		fb := decision.Fallback()
		g.Breaker = &breakerFallback{Kind: fb.Kind(), Tool: fb.Tool(), Rounds: fb.Rounds(), Reason: fb.Reason()}
	}
	return decision.To(), g
}

// backgroundHost adapts the task facts and logging the background breaker rule reads to the owner package. The
// package holds the breaker lock; todoNow takes the to-do read lock in the same order the old locked block did.
type backgroundHost struct{ s *Service }

func (h backgroundHost) TaskFact(id string) (background.TaskFact, bool) {
	t, ok := h.s.todoNow(id)
	if !ok {
		return background.TaskFact{}, false
	}
	if t.Supervision == nil {
		return background.NewTaskFact(t.DoneAt != nil, false, "", 0, time.Time{}), true
	}
	return background.NewTaskFact(
		t.DoneAt != nil, true, t.Supervision.state(t), len(t.Supervision.Reviews), t.Supervision.UpdatedAt), true
}

func (h backgroundHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
