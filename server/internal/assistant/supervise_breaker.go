package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Back off after an authorization denial or repeated all_stopped rounds without progress (#12650).
// Fall back to the main conversation once per window and suppress further wakes.

var (
	backgroundNoOpMax     = 2 // consecutive all_stopped rounds without progress
	backgroundBreakerBase = 30 * time.Minute
	backgroundBreakerMax  = 2 * time.Hour
)

type allStoppedSnapshot struct {
	key       string
	reviewLen int
	state     string
	done      bool
	updatedAt time.Time
}

// A round can start and end during dispatch. A denial can also occur entirely within one idle period.
type backgroundRoundRef struct {
	active  *backgroundActiveRound
	seq     uint64
	authSeq uint64
}

type backgroundActiveRound struct {
	seq         uint64
	deliveredAt time.Time
	allStopped  map[string]allStoppedSnapshot // todoID -> task state when the round was delivered
	progressed  bool                          // true after a qualifying receipt in this round
	authDenied  bool                          // true if assistant_denied occurred during this round
	deniedTool  string
}

type allStoppedBreakerState struct {
	noOps        int
	trips        int
	trippedUntil time.Time
	reason       string
	alerted      bool
}

type superviseBreaker struct {
	seq            uint64
	authSeq        uint64
	active         *backgroundActiveRound
	byTodo         map[string]*allStoppedBreakerState
	authTrips      int
	authUntil      time.Time
	authAlerted    bool
	lastDeniedTool string
	extraProbes    breakerreg.Registry
}

func backgroundBreakerBackoff(trips int) time.Duration {
	return supervisepure.BackgroundBreakerBackoff(trips, backgroundBreakerBase, backgroundBreakerMax)
}

func (r *superviseRounds) breakerSnapshots(now time.Time) []breakerreg.Snapshot {
	r.mu.Lock()
	var active []breakerreg.Snapshot
	if br := &r.breaker; !br.authUntil.IsZero() && now.Before(br.authUntil) {
		active = append(active, breakerreg.NewSnapshot("assistant.supervise_breaker", "auth", breakerreg.StateOpen, time.Time{}, cmp.Or(br.lastDeniedTool, "assistant_denied")))
	}
	for id, st := range r.breaker.byTodo {
		if st != nil && !st.trippedUntil.IsZero() && now.Before(st.trippedUntil) {
			active = append(active, breakerreg.NewSnapshot("assistant.supervise_breaker", "todo:"+id, breakerreg.StateOpen, time.Time{}, cmp.Or(st.reason, "repeated_noop")))
		}
	}
	r.mu.Unlock()
	return append(breakerreg.SummarizeClosed("assistant.supervise_breaker", active, breakerreg.DefaultMaxActive), r.breaker.extraProbes.Snapshots(now)...)
}

// Settle a missed TurnEnded before recording the next delivered digest.
func (s *Service) backgroundRoundDelivered(ctx context.Context, to string, msg relayMsg, now time.Time) {
	if msg.Tool != superviseTool || !s.isBackground(ctx, to) {
		return
	}
	var signals []superviseSignal
	if msg.Signals != "" {
		_ = json.Unmarshal([]byte(msg.Signals), &signals)
	}
	snapshots := map[string]allStoppedSnapshot{}
	for _, g := range signals {
		if g.Kind != sigAllStopped || g.Todo == "" {
			continue
		}
		snap := allStoppedSnapshot{key: g.Key}
		if t, ok := s.todoNow(g.Todo); ok {
			snap.done = t.DoneAt != nil
			if t.Supervision != nil {
				snap.reviewLen = len(t.Supervision.Reviews)
				snap.state = t.Supervision.state(t)
				snap.updatedAt = t.Supervision.UpdatedAt
			}
		}
		snapshots[g.Todo] = snap
	}
	r := &s.background.rounds
	r.mu.Lock()
	defer r.mu.Unlock()
	s.finalizeBackgroundRoundLocked(ctx, now)
	r.breaker.seq++
	r.breaker.active = &backgroundActiveRound{seq: r.breaker.seq, deliveredAt: now, allStopped: snapshots}
}

func (br *superviseBreaker) ensureTaskBreaker(id string) *allStoppedBreakerState {
	if br.byTodo == nil {
		br.byTodo = map[string]*allStoppedBreakerState{}
	}
	if br.byTodo[id] == nil {
		br.byTodo[id] = &allStoppedBreakerState{}
	}
	return br.byTodo[id]
}

// Only the current background supervisor and its verified forks can trip the authorization breaker.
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
	r := &s.background.rounds
	r.mu.Lock()
	defer r.mu.Unlock()
	br := &r.breaker
	br.authSeq++ // Even a denial inside the current window supersedes earlier dispatches.
	now := time.Now()
	if br.active != nil {
		br.active.authDenied = true
		br.active.deniedTool = tool
	}
	if !br.authUntil.IsZero() && now.Before(br.authUntil) {
		return // already tripped for this window
	}
	br.authTrips++
	backoff := backgroundBreakerBackoff(br.authTrips)
	br.authUntil, br.authAlerted, br.lastDeniedTool = now.Add(backoff), false, tool
	if br.active != nil {
		for todoID := range br.active.allStopped {
			st := br.ensureTaskBreaker(todoID)
			st.trips++
			st.trippedUntil, st.reason, st.alerted = br.authUntil, "assistant_denied", false
		}
	}
	s.logf("supervise: background supervisor hit assistant_denied on %s (session %s); backing off for %s", tool, short(session), backoff)
}

func (s *Service) noteBackgroundToolProgress(ctx context.Context, ref backgroundRoundRef, call ToolCall) {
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
	r := &s.background.rounds
	r.mu.Lock()
	defer r.mu.Unlock()
	br := &r.breaker
	round := ref.active
	if br.active != round || br.seq != ref.seq || round != nil && round.authDenied {
		return
	}
	if call.Name == "supervision_finish" {
		if round == nil {
			return
		}
		for id := range round.allStopped {
			delete(br.byTodo, id)
		}
	} else if todoID != "" {
		delete(br.byTodo, todoID)
	}
	if round != nil {
		round.progressed = true
	}
	if br.authSeq == ref.authSeq {
		br.authTrips, br.authUntil, br.authAlerted, br.lastDeniedTool = 0, time.Time{}, false, ""
	}
}

// A review can finish after a denial. Preserve that round's original backoff through settlement.
func (s *Service) resetBackgroundBreakerForTodo(todoID string) {
	if todoID == "" {
		return
	}
	r := &s.background.rounds
	r.mu.Lock()
	defer r.mu.Unlock()
	if active := r.breaker.active; active != nil && active.authDenied {
		st := r.breaker.byTodo[todoID]
		if _, stopped := active.allStopped[todoID]; stopped && st != nil && st.reason == "assistant_denied" {
			return
		}
	}
	delete(r.breaker.byTodo, todoID)
}

func (s *Service) backgroundRoundTurnEnded(ctx context.Context, sid string, now time.Time) {
	if !s.isBackgroundSession(ctx, sid) {
		return
	}
	r := &s.background.rounds
	r.mu.Lock()
	defer r.mu.Unlock()
	s.finalizeBackgroundRoundLocked(ctx, now)
}

func (s *Service) todoStateProgressed(todoID string, snap allStoppedSnapshot) bool {
	t, ok := s.todoNow(todoID)
	if !ok || t.DoneAt != nil || t.Supervision == nil {
		return true
	}
	return len(t.Supervision.Reviews) != snap.reviewLen || t.Supervision.state(t) != snap.state ||
		!snap.updatedAt.IsZero() && t.Supervision.UpdatedAt.After(snap.updatedAt)
}

// finalizeBackgroundRoundLocked settles the active background supervision round; r.mu is held.
func (s *Service) finalizeBackgroundRoundLocked(ctx context.Context, now time.Time) {
	br := &s.background.rounds.breaker
	active := br.active
	if active == nil {
		return
	}
	br.active = nil
	if active.progressed && !active.authDenied {
		for todoID := range active.allStopped {
			delete(br.byTodo, todoID)
		}
		br.authTrips, br.authUntil, br.authAlerted, br.lastDeniedTool = 0, time.Time{}, false, ""
		return
	}
	for todoID, snap := range active.allStopped {
		if !active.authDenied && s.todoStateProgressed(todoID, snap) {
			delete(br.byTodo, todoID)
			continue
		}
		st := br.ensureTaskBreaker(todoID)
		st.noOps++
		if !active.authDenied && st.noOps < backgroundNoOpMax {
			continue
		}
		if !st.trippedUntil.IsZero() && now.Before(st.trippedUntil) {
			continue // already tripped (e.g. by noteAssistantDenied during this same round)
		}
		st.trips++
		backoff := backgroundBreakerBackoff(st.trips)
		st.trippedUntil = now.Add(backoff)
		st.alerted = false
		if active.authDenied {
			st.reason = "assistant_denied"
		} else {
			st.reason = "repeated_noop"
		}
		s.logf("supervise: background supervisor circuit breaker tripped for task %s (%s after %d no-op round(s)); backing off for %s",
			todoID, st.reason, st.noOps, backoff)
	}
}

// applyBackgroundBreaker decides whether signal g routed to the background supervisor may wake it now, should fall
// back once to the main conversation, or should be suppressed during backoff (returns "" as destination).
func (s *Service) applyBackgroundBreaker(ctx context.Context, here Settings, to string, g superviseSignal, now time.Time) (string, superviseSignal) {
	if to == "" || to != here.BackgroundSupervisor || to == here.Main {
		return to, g
	}
	r := &s.background.rounds
	// If the background supervisor is already idle with an unfinalized round (e.g. TurnEnded was missed across a
	// reconnect), settle that round before deciding the next wake.
	r.mu.Lock()
	hasActive := r.breaker.active != nil
	r.mu.Unlock()
	if hasActive {
		if c, ok := s.session(ctx, s.directionMachine(ctx, here, to), to); ok && !c.Starting && c.Status != proto.StatusWorking {
			r.mu.Lock()
			s.finalizeBackgroundRoundLocked(ctx, now)
			r.mu.Unlock()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	br := &r.breaker
	if !br.authUntil.IsZero() && now.Before(br.authUntil) {
		if !br.authAlerted && here.Main != "" {
			br.authAlerted = true
			if st := br.byTodo[g.Todo]; st != nil {
				st.alerted = true
			}
			g.To = here.Main
			g.Breaker = &breakerFallback{Kind: prompts.BreakerAuth, Tool: cmp.Or(br.lastDeniedTool, "assistant tool")}
			s.logf("supervise: background supervisor auth breaker open; falling back task %s (%s) once to main conversation", g.Todo, g.Kind)
			return here.Main, g
		}
		s.logf("supervise: background supervisor auth breaker open until %s; suppressing %s for task %s", br.authUntil.Format(time.RFC3339), g.Kind, g.Todo)
		return "", g
	}
	if g.Kind == sigAllStopped {
		if st := br.byTodo[g.Todo]; st != nil && !st.trippedUntil.IsZero() && now.Before(st.trippedUntil) {
			if !st.alerted && here.Main != "" {
				st.alerted = true
				g.To = here.Main
				g.Breaker = &breakerFallback{Kind: prompts.BreakerAllStopped, Rounds: st.noOps, Reason: st.reason}
				s.logf("supervise: background supervisor all_stopped breaker open for task %s (%s); falling back once to main conversation", g.Todo, st.reason)
				return here.Main, g
			}
			s.logf("supervise: background supervisor all_stopped breaker open for task %s until %s; suppressing wake", g.Todo, st.trippedUntil.Format(time.RFC3339))
			return "", g
		}
	}
	return to, g
}
