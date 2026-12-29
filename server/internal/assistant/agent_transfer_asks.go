package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardroute"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/proto"
)

// transferPendingAsks moves supervisor-held cards and untried queued signals to the current assignment.
// Owner-held cards keep their state; in-doubt relays retain their identity and cannot be replayed to the old recipient.
// routingMu is held by the caller.
func (s *Service) transferPendingAsks(ctx context.Context, t Todo) error {
	return s.retargetPendingAsksLocked(ctx, "", t.Supervision.Supervisor, map[string]bool{t.ID: true}, t.Supervision.transferID)
}

type transferRouteSnapshot struct {
	route     cardroute.Snapshot
	ptr       *cardroute.Route
	createdAt time.Time
}

func (s *Service) transferCardBelongsToTodo(tid, machine, session string) bool {
	if tid == "" || session == "" {
		return false
	}
	canon := s.canonical(machine)
	if t, ok := s.openTodoOfAgent(canon, session); ok && t.ID == tid {
		return true // precise active session->task binding
	}
	t, ok := s.todoNow(tid)
	if !ok {
		return false
	}
	return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
		return a.SessionID == session && ((canon == "" && a.MachineID == "") ||
			(canon != "" && a.MachineID != "" && s.canonical(a.MachineID) == canon))
	})
}
func (s *Service) retargetDirectionSignalsLocked(ctx context.Context, oldID, target string, todos map[string]bool) error {
	if err := s.retargetPendingAsksLocked(ctx, oldID, target, todos); err != nil {
		return err
	}
	if oldID == "" || target == "" || oldID == target || len(todos) == 0 {
		return nil
	}
	if err := s.accept.Retarget(ctx, oldID, target, todos); err != nil {
		s.logf("direction handoff %s -> %s: update ask RaisedBy: %v", short(oldID), short(target), err)
	}
	return nil
}
func (s *Service) retargetPendingAsksLocked(ctx context.Context, oldID, target string, todos map[string]bool, intent ...string) error {
	b := &s.supervise
	s.restoreSupervisePending(ctx)
	b.mu.Lock()
	loaded := b.pendingLoaded
	b.mu.Unlock()
	if !loaded {
		return fmt.Errorf("retry transfer after pending supervision recovery")
	}
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	cfg := s.settings(ctx)
	matchesTodo := func(todoID, queueTo string, g superviseSignal) bool {
		if todos[todoID] {
			return true
		}
		if oldID == "" || (queueTo != oldID && g.To != oldID && g.Recipient != oldID && g.RaisedBy != oldID) {
			return false
		}
		cur, ok := s.todoNow(todoID)
		if !ok || cur.closedForGood() || cur.Cancelled() {
			return false
		}
		if supervisorOf(cur) == target {
			return true
		}
		if s.agentSupervised(cur) {
			up, _ := s.supervisorAboveTask(ctx, cur)
			return up == target
		}
		return false
	}
	var plan supervisequeue.Assignments
	normalize := func(g superviseSignal) (superviseSignal, bool) {
		if !matchesTodo(g.Todo, "", g) {
			return g, false
		}
		if at, moved := plan.Moved(g.Todo, g.Generation); isStop(g) && moved {
			g.Generation, g.To, g.Recipient = at, target, ""
			g.batchTo, g.batchUntil = "", time.Time{}
			return g, true
		}
		if g.Kind == sigAsk {
			next := s.currentSupervisorSignal(g)
			if oldID != "" && next.To == oldID {
				next.To = target
			}
			return next, next.To != g.To
		}
		escalation := g.Kind == sigEscalated || g.Kind == sigStuckEscalated || g.Kind == sigLeaderStuck || g.Kind == sigLeaderDown
		changed, reset := supervisequeue.Retarget(oldID, target, &g.To, &g.Recipient, &g.RaisedBy, escalation,
			g.Kind == sigAgentSendReplies || g.TaskResultID != "", g.Kind == sigReview, func() string { return s.digestTo(ctx, cfg, g) })
		if reset {
			g.batchTo, g.batchUntil = "", time.Time{}
		}
		return g, changed
	}
	// Only ordinary asks need reconstruction before the route changes.
	// Stop reservations retire with the journaled assignment below.
	var release []superviseSignal
	var open supervisequeue.OpenReceipts
	var snapshot supervisequeue.StopSnapshot
	if !s.superviseOutbox().Read(ctx, func(queues map[string][]relayMsg, pending map[string]superviseSignal) {
		snapshot = queuedStops(queues)
		for _, g := range pending {
			if isStop(g) {
				snapshot.Observe(g.Todo, g.Generation)
			}
		}
		open = supervisequeue.OpenLeaders(s.legacyBackgroundTold().Record().Entries(), leaderEvent)
		for msg, signals := range queuedSupervision(queues) {
			if msg.Withdrawn || !msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero() || msg.to == target {
				continue
			}
			for _, g := range signals {
				if !isStop(g) && matchesTodo(g.Todo, msg.to, g) && (g.Kind == sigAsk || (oldID != "" && msg.to == oldID) || s.digestTo(ctx, cfg, g) == target || (s.digestTarget(ctx, cfg, g) != "" && s.digestTarget(ctx, cfg, g) != msg.to)) {
					release = append(release, g)
				}
			}
		}
	}) {
		return fmt.Errorf("supervisor saved; pending card queue unavailable: retry the transfer")
	}
	if _, err := s.releaseSupervision(ctx, release, s.webBase(ctx)); err != nil {
		return err
	}
	var fresh []superviseSignal
	now := time.Now()
	_, history, err := supervisequeue.LoadHistory(ctx, s.store(), &s.tasks.turns.judging, superviseDedupKey, &b.dedup)
	if err != nil {
		return err
	}
	for slot, stored := range history {
		snapshot.ObserveHistory(slot, stored.Todo, stored.At)
	}
	assignments := todos
	if oldID != "" {
		// Direction metadata and reminders also move for workers whose
		// actual supervisor remains a leader session.
		assignments = map[string]bool{}
		for id := range todos {
			if cur, ok := s.todoNow(id); ok && supervisorOf(cur) == target && cur.Supervision != nil {
				assignments[id] = true
				snapshot.BindTransfer(id, cur.Supervision.transferID)
			}
		}
	}
	plan = supervisequeue.PlanAssignments(history, open, snapshot, assignments, target, now, b.lastStopReservation, readFingerprint, intent...)
	moved := s.fleet.cards.Transfer(target, now, func(todo, from string, ix proto.Interaction) string {
		// Bind an unassociated route to the single moved task only after proving the source session belongs to it
		// (active session link or linked agent). A terminal fallback can move a genuinely task-owned card without
		// stamping todo; an unrelated standalone Inbox card must never gain a guessed task reviewer.
		if todo == "" && len(todos) == 1 {
			for tid := range todos {
				if s.transferCardBelongsToTodo(tid, ix.MachineID, ix.SessionID) {
					todo = tid
				}
			}
		}
		if todo == "" || !matchesTodo(todo, from, superviseSignal{Todo: todo, To: from}) {
			return ""
		}
		return todo
	})
	for _, m := range moved.Moves {
		fresh = append(fresh, superviseSignal{Todo: m.Todo, Kind: sigAsk, To: target, Machine: m.Ix.MachineID,
			Session: m.Ix.SessionID, Key: m.Ix.ID + "@0", At: now})
	}
	// The pending outbox is authoritative over older queued stretches. One checkpoint retires the old
	// destination and admits the new one; an idle new supervisor need not wait for the old one's turn.
	b.mu.Lock()
	b.init()
	moves := supervisequeue.Reassign(superviseMail{}, fresh, b.pending, superviseSignal.id, mergeSignals, normalize,
		func(to string, g, n superviseSignal) bool {
			if isStop(g) && n.Generation.After(g.Generation) {
				return true
			}
			dest := s.digestTarget(ctx, cfg, n)
			return matchesTodo(g.Todo, to, g) && to != target && (n.To == target || (oldID != "" && to == oldID) || (dest != "" && dest != to))
		},
		func(to string, msg relayMsg) bool {
			return to != target && s.legacySupervisionAllStaleFor(ctx, cfg, to, msg.Text)
		})
	committed, err := s.settlingOutbox(plan.Stage).Reassign(ctx, moves)
	if err != nil {
		s.fleet.cards.UndoTransfer(moved)
		b.mu.Unlock()
		return fmt.Errorf("supervisor saved; pending card checkpoint failed: retry the transfer: %w", err)
	}
	b.pending = committed
	err = s.updateDedupLocked(ctx, dedupChange{}, func(next map[string]superviseFingerprint) {
		supervisequeue.AdvanceAssignments(next, plan, readFingerprint, stampStop)
	})
	for todo := range plan {
		if _, moved := plan.Moved(todo, history[supervisequeue.AssignmentSlot(todo)].At); moved {
			delete(b.sent, superviseSignal{Todo: todo, Kind: sigAllStopped}.id())
		}
	}
	signalsMoved, requeued, retargeted := moves.Changed()
	for _, g := range slices.Concat(signalsMoved, retargeted, fresh) {
		if !isStop(g) {
			delete(b.sent, g.id())
		}
	}
	s.scheduleDigestLocked(now)
	b.mu.Unlock()
	reviews := map[string]bool{}
	for _, g := range slices.Concat(requeued, retargeted) {
		if g.Kind == sigReview && !reviews[g.Todo] {
			reviews[g.Todo] = true
			s.retargetTurnSignalRecipient(ctx, g.Todo, target)
		}
	}
	return err
}

// currentSupervisorSignal uses the same persisted ordinary recipient at admission, dispatch and queue recheck.
// Ask rungs and owner escalations retain their distinct state. It also repairs a supervisor-write/queue-checkpoint crash.
func (s *Service) currentSupervisorSignal(g superviseSignal) superviseSignal {
	if g.matterWake() || g.Kind == sigAgentSendReplies || g.TaskResultID != "" || g.Kind == sigLeaderStuck || g.Kind == sigLeaderDown || (g.Kind == sigDecide && g.Unreachable && g.Recipient != "") {
		return g // a send already bound to a conversation keeps its destination
	}
	if g.Kind != sigAsk {
		if t, ok := s.todoNow(g.Todo); ok && t.Supervision.assigned() && g.Kind != sigEscalated && g.Kind != sigStuckEscalated {
			to := t.Supervision.Supervisor
			if (g.todoV2Wake() || isStop(g)) && s.agentSupervised(t) {
				to = "" // the worker signal goes through leaderRoute to the assigned Agent session
			}
			if g.To != to {
				g.batchTo, g.batchUntil = "", time.Time{}
			}
			g.To = to
		}
		return g
	}
	id, step, _ := strings.Cut(g.Key, "@")
	to, ok, gone := s.fleet.cards.SignalFor(id, g.Todo)
	if ok {
		g.To = to
		g.batchTo, g.batchUntil = "", time.Time{}
	} else if gone && step == "0" {
		if t, ok := s.todoNow(g.Todo); ok && t.Supervision != nil && t.Supervision.assigned() {
			g.To = t.Supervision.Supervisor
		}
	}
	return g
}
func (s *Service) askRelayDelivered(to string, msg relayMsg) {
	signals, _ := decodeDigestSignals(msg.Signals)
	for _, g := range signals {
		if g.Kind != sigAsk {
			continue
		}
		ids := make([]string, len(g.Cards))
		for i, card := range g.Cards {
			ids[i] = card.ID
		}
		s.fleet.cards.NoteAsksDelivered(g.Todo, to, ids)
	}
}

// A restored card already represented by a durable queued ask must not create a second notification while that
// queue is being retargeted. The structured ask is rendered from the current held cards at the last boundary.
func (s *Service) askAlreadyQueued(todo, to string) (queued bool) {
	s.superviseOutbox().Read(context.Background(), func(queues map[string][]relayMsg, _ map[string]superviseSignal) {
		for msg, list := range queuedSupervision(queues) {
			queued = queued || msg.TriedAt.IsZero() && !msg.Withdrawn && slices.ContainsFunc(list, func(g superviseSignal) bool {
				return g.Todo == todo && g.Kind == sigAsk && s.currentSupervisorSignal(g).To == to
			})
		}
	})
	return queued
}
