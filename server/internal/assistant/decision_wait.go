package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/proto"
)

// Decisions that can wait (#4930, docs/assistant/todos.md "Decisions that can wait"): a supervisor's needs_user review
// may say its decision can wait (task_review can_wait). Such a decision is raised without a push to the owner's phone
// and without a card: it is on its to-do at once (Needs you in the apps, the board), and the next briefing with facts
// lists it under "To verify" with its recommendation, where it is answered. It is the same ask as any decision's
// (acceptAsk, ForBriefing set while it waits for a briefing), so its default, its recheck and the owner's fixed
// answers are unchanged. A decision that cannot be undone or that other people will see, and one a daily briefing
// with facts is on but not due for in time (decisionWaits), is pushed as before. One that the briefing on did not
// bring to the owner is pushed after all (sweepWaitingDecisions), so it is late at worst, never lost. With no daily
// briefing with facts on at all, a decision that can wait is never pushed: it stays in Needs you, where the owner
// answers it, and its reversible default is taken at its deadline as any other's (the supervisor's call that it can
// wait is not overruled by turning briefings off).

// decisionWaits says a decision marked can_wait is held for the briefing when raised at now: why
// only the owner decides (why), its deadline (zero: none) and whether taking its recommendation at
// the deadline can be undone. Else why not, in the words task_review answers with.
func (s *Service) decisionWaits(ctx context.Context, why string, deadline time.Time, reversible bool, now time.Time) (bool, string) {
	return directionwake.Waits(deadline, reversible, neverDefault(why), s.briefingDue(ctx, now), now)
}

// cannotUndo keeps the historical root predicate for callers; the rule lives in directionwake.
func cannotUndo(why string, deadline time.Time, reversible bool) bool {
	return directionwake.CannotUndo(deadline, reversible, neverDefault(why))
}

// briefingDue is when the next daily routine with facts runs after now, zero when none is on: the
// routines the questions that can wait count on (laterBriefed).
func (s *Service) briefingDue(ctx context.Context, now time.Time) time.Time {
	loc := s.location(ctx)
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return time.Time{}
	}
	defer sc.Mu.Unlock()
	return schedule.FirstFactsDailyRun(sc.Tasks, now, loc)
}

// waitOver keeps the root name for the sweep; the pure rule is directionwake.WaitOver.
func waitOver(a *acceptAsk, briefed bool, now time.Time) string {
	return directionwake.WaitOver(
		directionwake.NewDecisionFacts(a.AskedAt, a.Deadline, a.DueAt, a.AcceptedAt, a.MainToldAt, a.AgentReply != nil, a.ForBriefing),
		briefed, now)
}

// sweepWaitingDecisions pushes each decision held for a briefing that none brought to the owner in time (waitOver).
// The hold ends once the hub took the push (or none is due: a muted or health conversation's); a push the hub did not
// take leaves it held, and the next sweep tries again. Its card is then due as when a decision is raised
// (retryAcceptance, counted from the push), and a leader's is told to the main conversation now, not when it was
// raised. One the owner hid has been seen: its wait ends without a push.
func (s *Service) sweepWaitingDecisions(now time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	b := &s.accept
	b.mu.Lock()
	if !s.loadAcceptLocked(ctx) {
		b.mu.Unlock()
		return
	}
	held := map[string]acceptAsk{}
	for id, a := range b.asks {
		if heldForBriefing(a) {
			held[id] = *a
		}
	}
	b.mu.Unlock()
	if len(held) == 0 {
		return // nothing is held: the schedule is not even read
	}
	briefed := s.laterBriefed(ctx)
	ids := make([]string, 0, len(held))
	for id := range held {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		a := held[id]
		t, ok := s.todoNow(id)
		if !ok || acceptAskEnded(&a, t) || acceptAskStale(&a, t) || !a.RecheckAt.IsZero() {
			continue // it is over, or is back with its supervisor for fresh facts
		}
		if !briefed {
			// No briefing on: the decision stays in Needs you and is never pushed, but after a
			// long enough hold main is told once (#33596 B), still without a phone push.
			s.heldMainFallbackNotify(ctx, id, &a, t, now)
			continue
		}
		why := waitOver(&a, briefed, now)
		if why == "" {
			continue // it still waits
		}
		dismissed, err := s.decisionDismissed(ctx, t)
		if err != nil {
			continue // not known: the next sweep asks again
		}
		if dismissed {
			s.endWait(ctx, id, a.AskedAt, time.Time{})
			continue
		}
		if cur, ok := s.askCopy(id); !ok || !heldForBriefing(&cur) || !cur.AskedAt.Equal(a.AskedAt) {
			continue // answered, or a briefing brought it to the owner, while the others were pushed
		}
		if _, err := s.pushDecisionErr(ctx, id); err != nil {
			s.logf("task %s: its decision could wait, but %s: its push did not go out (tried again on the next sweep)", id, why)
			continue
		}
		if !s.endWait(ctx, id, a.AskedAt, now) {
			continue
		}
		s.logf("task %s: its decision could wait, but %s: pushed", id, why)
		if s.heldEscalates(ctx, t, &a) && a.MainToldAt.IsZero() { // held back when it was raised (supervise_review.go); told once already skips
			s.escalateToMain(ctx, cmp.Or(a.RaisedBy, t.Supervision.Supervisor), t, t.Supervision.Round, a.Reason, a.Recommend, false, false)
		}
	}
}

// heldEscalates: the main conversation is told of task t's held decision a now that it is pushed: a leader conversation
// or the background supervisor raised it (RaisedBy; the background supervisor's tasks name the main conversation in
// their ledgers, so the ledger alone does not say). One kept by a manager from before RaisedBy is told when its task
// is a leader's, as it was then.
func (s *Service) heldEscalates(ctx context.Context, t Todo, a *acceptAsk) bool {
	if t.Supervision == nil {
		return false
	}
	role := s.supervisionRoleOf(ctx, cmp.Or(a.RaisedBy, t.Supervision.Supervisor))
	return role.IsLeader() || role.IsBackground()
}

// heldForBriefing: a is a decision that waits for a briefing to bring it to the owner.
func heldForBriefing(a *acceptAsk) bool {
	return a != nil && decideAsk(a) && a.ForBriefing && !a.AskedAt.IsZero() && a.AcceptedAt.IsZero() && a.AgentReply == nil
}

// waitsForBriefing: task id's decision is kept and held for a briefing.
func (s *Service) waitsForBriefing(id string) bool {
	a, ok := s.askCopy(id)
	return ok && heldForBriefing(&a)
}

// endWait marks task id's decision asked at as no longer held for a briefing; false when it is not held (answered,
// brought to the owner by a briefing meanwhile, or another round asks). pushed (zero: it was not) is when it was
// pushed after all: its card is due from then. A write that fails is logged and the hold stays ended in memory: the
// push went, and it is not sent every minute while the store is away (after a restart it goes once more).
func (s *Service) endWait(ctx context.Context, id string, asked, pushed time.Time) bool {
	b := &s.accept
	b.mu.Lock()
	defer b.mu.Unlock()
	cur := b.asks[id]
	if !heldForBriefing(cur) || !cur.AskedAt.Equal(asked) {
		return false
	}
	cur.ForBriefing, cur.RaisedBy = false, ""
	if !pushed.IsZero() {
		cur.PushedAt, cur.NoCard = pushed.UTC(), false
	}
	s.saveAcceptLocked(ctx)
	return true
}

// briefListed: a briefing with the rows of f reached the owner: its run ended and its finished push says its counts,
// and the run's `brief` item lists every row (briefPush). The decisions among them that were held for a briefing have
// now been put to the owner: they are not pushed later (sweepWaitingDecisions). Only the round the row was made for
// counts. The rows a briefing's Lark card shows end their hold the same way (briefAsked).
func (s *Service) briefListed(f *briefFacts) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b := &s.accept
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadAcceptLocked(ctx) {
		return
	}
	changed := false
	for _, r := range f.Accept {
		if a := b.asks[r.ID]; a != nil && a.ForBriefing && a.AskedAt.Equal(r.Asked) {
			a.ForBriefing, changed = false, true
		}
	}
	if changed {
		s.saveAcceptLocked(ctx)
	}
}

// directionWakeCheck reads, without writing, what would wake leader's direction now: running or
// queued tasks, follow-up schedules sourced from the leader conversation, watches, future parks and
// open decisions. excludeTodoID removes the decision under review from the scheduled counters (the
// "remove this task, what remains" check). ok is false when the schedule, the todo ledger, the
// acceptance ledger or the supervisor registry cannot be read; callers then fail closed and do not
// notify (#33595/#33596). A linked agent counts as running only while its session is working a turn;
// a stopped sibling awaiting review is not running, and a session whose state cannot be checked
// fails closed as running.
func (s *Service) directionWakeCheck(ctx context.Context, leader, excludeTodoID string, now time.Time) (directionwake.State, bool) {
	tasks, runs, _, err := s.schedule().PeekSchedule(ctx)
	if err != nil {
		return directionwake.State{}, false
	}
	// FreshEachRun tasks start a new conversation per run; the run record keeps the originating
	// session, so follow-ups are matched by source rather than the current SessionID (#33595).
	origins := schedule.OriginSessions(runs)
	loc := s.location(ctx)
	followups := 0
	for _, t := range tasks {
		if directionwake.FollowupFromLeader(t.SessionID, origins[t.ID], leader) && t.NextRunActive(now, loc, false) {
			followups++
		}
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return directionwake.State{}, false
	}
	b := &s.accept
	b.mu.Lock()
	acceptOK := s.loadAcceptLocked(ctx)
	asks := make(map[string]acceptAsk, len(b.asks))
	if acceptOK {
		for id, a := range b.asks {
			if a != nil {
				asks[id] = *a
			}
		}
	}
	b.mu.Unlock()
	leaders, ok := s.directionLeadIDs(ctx)
	if !ok {
		return directionwake.State{}, false
	}
	var candidates []Todo
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || t.Cancelled() || !todoMatchesSupervisorDirection(*t, leader, leader, leaders) {
			continue
		}
		candidates = append(candidates, copyTodoLocked(t))
	}
	s.todos.mu.RUnlock()
	items := make([]directionwake.Todo, 0, len(candidates))
	for _, t := range candidates {
		active := t.planPending || !directionIdle(&t) && s.directionAgentWorking(ctx, t)
		watch := false
		var parkedUntil time.Time
		if v := t.Supervision; v != nil {
			if p := v.parking(); p != nil && !p.WatchStopped {
				parkedUntil = p.Until
				if p.Evidence != nil && (p.Evidence.Watch != nil || p.Evidence.Kind == "watch") || p.AgentWait != nil {
					watch = true
				}
			}
		}
		if pendingAgentWaitReview(t, now) != nil || undispatchedExternalWait(t) {
			watch = true
		}
		heldAsk, ownerAsk := false, false
		if a, ok := asks[t.ID]; ok {
			switch {
			case heldForBriefing(&a):
				heldAsk = true
			case decideAsk(&a) && a.AcceptedAt.IsZero() && a.AgentReply == nil:
				ownerAsk = true
			}
		}
		items = append(items, directionwake.NewTodoFacts(t.ID, active, watch, parkedUntil, heldAsk, ownerAsk))
	}
	if !acceptOK {
		return directionwake.State{}, false
	}
	w := directionwake.Count(directionwake.NewInputs(now, followups, excludeTodoID, items...))
	s.admission.mu.Lock()
	w = w.WithActive(s.admission.directionClaims[leader])
	s.admission.mu.Unlock()
	return w, true
}

// directionIdleReceiptHint appends the #33595 A sentence to a closing tool receipt when the call
// succeeded, the tool is one of the closing triggers, the caller is a direction lead, and the
// post-call wake state is fully empty (no task, follow-up, watch, park or open decision). It runs
// in runTool's defer after the call committed, so the just-finished task/follow-up is already
// gone from the check. Any unreadable state stays silent (fail closed).
func (s *Service) directionIdleReceiptHint(ctx context.Context, self, name string, args []byte, receipt string, callErr error) string {
	if callErr != nil || receipt == "" {
		return receipt
	}
	if !directionwake.ReceiptAppliesArgs(name, args) { // pure condition first
		return receipt
	}
	if strings.TrimSpace(self) == "" || !s.supervisionRoleOf(ctx, self).IsLeader() {
		return receipt
	}
	wake, ok := s.directionWakeCheck(ctx, self, "", time.Now())
	if !ok || !wake.FullyEmpty() {
		return receipt
	}
	return directionwake.AppendReceiptHint(receipt, directionwake.ReceiptHint)
}

// directionLeadIDs are the direction seats in the supervisor registry; false when it cannot be read.
func (s *Service) directionLeadIDs(ctx context.Context) ([]string, bool) {
	seats, err := s.supervisors(ctx).ActiveSupervisors(ctx)
	if err != nil {
		return nil, false
	}
	var ids []string
	for _, seat := range seats {
		if seat.IsDirection() {
			ids = append(ids, seat.ID)
		}
	}
	return ids, true
}

// directionAgentWorking reports whether t has a linked agent working a turn now: a working session, or
// one whose state cannot be checked (fail closed: the direction may still be pushing it).
func (s *Service) directionAgentWorking(ctx context.Context, t Todo) bool {
	if v := t.Supervision; v != nil && v.State == reviewPending {
		return false // stopped for its supervisor's review: not work the direction is pushing (#33596)
	}
	for _, a := range t.Agents {
		if !a.active() || a.StartError != "" {
			continue
		}
		_, c, err := s.findAgent(ctx, a.MachineID, a.SessionID)
		if err != nil {
			return true // unknown state: fail closed, the agent may be working
		}
		if c.Status == proto.StatusWorking || c.State == proto.StateWorking || c.State == proto.StateNeedsYou {
			return true
		}
	}
	return false
}

// markAskMainTold records that id's held decision was told to main; false when it was already told,
// is not held, or the ledger cannot be written.
func (s *Service) markAskMainTold(ctx context.Context, id string) bool {
	b := &s.accept
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadAcceptLocked(ctx) {
		return false
	}
	a := b.asks[id]
	if a == nil || !a.MainToldAt.IsZero() {
		return false
	}
	a.MainToldAt = time.Now().UTC()
	s.saveAcceptLocked(ctx)
	return true
}

// heldMainFallbackNotify is the no-briefing fallback (#33596 B): a held leader/background decision
// that no briefing will bring to the owner is told to main once after directionwake.FallbackAfter, still
// without a phone push. The held semantics and the owner's Needs-you answer are unchanged.
func (s *Service) heldMainFallbackNotify(ctx context.Context, id string, a *acceptAsk, t Todo, now time.Time) {
	if !s.heldEscalates(ctx, t, a) {
		return
	}
	if !directionwake.HeldFallbackDue(a.AskedAt, a.MainToldAt, now, directionwake.FallbackAfter) {
		return
	}
	cur, ok := s.askCopy(id)
	if !ok || !heldForBriefing(&cur) || !cur.AskedAt.Equal(a.AskedAt) || !cur.MainToldAt.IsZero() {
		return
	}
	dismissed, err := s.decisionDismissed(ctx, t)
	if err != nil {
		return // not known: the next sweep asks again
	}
	if dismissed {
		s.endWait(ctx, id, cur.AskedAt, time.Time{})
		return
	}
	if !s.markAskMainTold(ctx, id) {
		return
	}
	s.escalateToMain(ctx, cmp.Or(cur.RaisedBy, t.Supervision.Supervisor), t, t.Supervision.Round, cur.Reason, cur.Recommend, true, true)
}
