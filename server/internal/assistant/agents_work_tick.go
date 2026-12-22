package assistant

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ---- the tick ----

// workLoop runs the tick until ctx ends.
func (s *Service) workLoop(ctx context.Context) {
	t := time.NewTicker(workEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.checkToolLoops(ctx)
			if s.workActive(ctx) {
				s.workTick(ctx, now)
			}
		}
	}
}

// workTick: due wakes go out, cards past their day go, turns that ended unseen while the manager was away (or whose
// triage failed a while ago) are triaged, and the number of unread sessions is sampled.
func (s *Service) workTick(ctx context.Context, now time.Time) {
	if !s.loadWork(ctx) {
		return
	}
	v := s.newWorkView(ctx)
	full := s.workOn(ctx) // off: only transient errors' "Continue" (transient_retry)
	s.work.mu.Lock()
	s.work.init()
	var due, quotaDue, waits, cards [][2]string
	agents := map[[2]string]proto.WorkAgent{}
	for k, e := range s.work.entries {
		switch {
		case !full:
			if e.WakeAt != nil && !e.WakeAt.After(now) && e.Work.CI == nil {
				if e.Work.On == proto.WaitTransient {
					due = append(due, k)
				} else if !e.Work.ResetsAt.IsZero() {
					quotaDue = append(quotaDue, k) // classify outside work.mu; ordinary workers remain untouched
				}
			}
		case e.WakeAt != nil && !e.WakeAt.After(now):
			due = append(due, k)
		case e.WakeAt != nil && e.Work.On == proto.WaitAgent && e.Work.Agent != nil:
			waits, agents[k] = append(waits, k), *e.Work.Agent
		case e.InteractionID != "":
			cards = append(cards, k)
		}
	}
	sample := full && now.Sub(s.work.sampleAt) >= workSampleGap
	if sample {
		s.work.sampleAt = now
	}
	prune := now.Sub(s.work.pruneAt) >= 24*time.Hour
	if prune {
		s.work.pruneAt = now
	}
	backfill := now.Sub(s.work.backfillAt) >= workBackfillEvery
	if backfill {
		s.work.backfillAt = now
	}
	s.work.mu.Unlock()
	for _, k := range quotaDue {
		if c, ok := v.session(k[0], k[1]); ok && s.protectedQuotaWait(ctx, k[0], c) {
			due = append(due, k)
		}
	}
	for _, k := range waits {
		if s.agentStopped(v, agents[k]) {
			due = append(due, k)
		}
	}
	for _, k := range due {
		if e, ok := s.workEntry(k); ok && e.Work.CI != nil {
			s.startCIPoll(ctx, k, now)
			continue
		}
		s.workWake(ctx, v, k, now)
	}
	for _, k := range cards {
		s.cardTick(ctx, v, k, now)
	}
	if backfill {
		s.backfillWork(ctx, v, now)
	}
	if sample {
		s.sampleWork(v)
	}
	if st := s.workDB(); prune && st != nil {
		if err := st.PruneSessionWork(ctx, now.Add(-workKeep)); err != nil {
			s.logf("work: prune: %v", err)
		}
		s.ownerWords().Prune(ctx, now.Add(-workKeep)) // the queue of the owner's words is kept as long
	}
}

// agentStopped: the agent a session waits for is not working any more (or is gone).
func (s *Service) agentStopped(v *workView, a proto.WorkAgent) bool {
	if _, ok := v.device(string(a.MachineID)); !ok {
		return false // its machine is away: the fallback wake decides
	}
	c, ok := v.session(string(a.MachineID), string(a.SessionID))
	return !ok || c.Status != proto.StatusWorking
}

// wakeWaitersOn: sid on machine stopped; agents waiting for it are due now.
func (s *Service) wakeWaitersOn(machine, sid string) {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	s.work.init()
	now := time.Now().UTC()
	for _, e := range s.work.entries {
		if a := e.Work.Agent; e.WakeAt != nil && e.Work.On == proto.WaitAgent && a != nil && a.MachineID == wireids.MachineID(machine) && a.SessionID == wireids.SessionID(sid) {
			e.WakeAt, e.Work.WakeAt = &now, now
		}
	}
}

// workGuard: the manager may act on e now — the session is still stopped on the same turn, nothing pending or queued,
// not looked at in herdr (apart from an open task's mechanical transient retry), its machine up, and its todo not
// completed. ownCard: the manager's card for it may be pending.
func (s *Service) workGuard(v *workView, e db.SessionWork, ownCard bool) (proto.Session, string) {
	d, devOK := v.device(e.MachineID)
	if !devOK || !d.Reachable {
		return proto.Session{}, "offline"
	}
	c, ok := v.session(e.MachineID, e.SessionID)
	if v.failed[e.MachineID] {
		return c, "offline" // the hub could not say: nothing is decided on it now
	}
	closed, err := s.completedTodo(v.ctx, e.MachineID, e.SessionID)
	if err != nil {
		return c, "todo state unavailable"
	}
	dirKey := func(dir string) string { return homeDirKey(dir, d.Home, d.HomeReal) }
	if closed || (ok && s.isSupersededWorkspaceOrphanWithKey(v.ctx, e.MachineID, c, dirKey)) {
		return c, "task done"
	}
	if !ownCard && s.followUpsHeld(e.MachineID, e.SessionID) {
		return c, "held: the owner said this task is not what they asked" // until its supervisor looks (decision.go)
	}
	if !ownCard && s.parkedSession(e.MachineID, e.SessionID) {
		return c, "held: its task is parked" // a turn of its agent would end the parking (parked.go)
	}
	switch {
	case !ok:
		return c, "gone"
	case c.HiddenByDirectory():
		return c, "hidden by directory"
	case proto.UnrecoverableTurnErrorCode(c.TurnError) != "" || c.TurnErrorKind == proto.TurnErrorUnrecoverable:
		return c, "conversation invalid"
	case c.ReadOnlyReason != "":
		return c, "read-only"
	case c.Status == proto.StatusWorking || !sameTurn(c, e.TurnAt):
		return c, "moved on"
	case c.Status == proto.StatusIdle:
		_, open := s.openTodoOfAgent(e.MachineID, e.SessionID)
		protected := !e.Work.ResetsAt.IsZero() && s.protectedQuotaWait(v.ctx, e.MachineID, c)
		if !turnread.MechanicalWakeSurvivesIdle(e.Work, protected, open) && !(e.Work.On == proto.WaitTransient && turnrecovery.CanBackfillIdle(c, true)) {
			return c, "looked at in herdr"
		}
	case c.Status != proto.StatusDone:
		return c, "not stopped"
	case !ownCard && sessionTurnErrorCode(c) == proto.TurnErrorModelFallbackUnavailable:
		return c, "refusal fallback needs recovery" // also cancels a continuation queued before the fallback was known
	case turnread.OwnerQueuedInput(c):
		return c, "input queued"
	case c.PendingInteractions > 0 && !(ownCard && c.PendingInteractions == 1 && e.InteractionID != ""):
		return c, "asking"
	}
	return c, ""
}

// workWake sends what is due for k: "Continue" after a transient error, the continue once a usage limit reset, or a
// wake for a wait.
func (s *Service) workWake(ctx context.Context, v *workView, k [2]string, now time.Time) {
	s.work.mu.Lock()
	s.work.init()
	if s.work.retrying == nil {
		s.work.retrying = map[[2]string]bool{}
	}
	if s.work.retrying[k] {
		s.work.mu.Unlock()
		return
	}
	s.work.retrying[k] = true
	s.work.mu.Unlock()
	defer func() {
		s.work.mu.Lock()
		delete(s.work.retrying, k)
		s.work.mu.Unlock()
	}()
	e, ok := s.workEntry(k)
	if !ok || e.WakeAt == nil || e.Work.On == proto.WaitTransient && e.WakeAt.After(now) || !e.Work.RetiredAt.IsZero() {
		return
	}
	// Read again right before acting: the pass's view may be a send or two old.
	c, why := s.workGuard(s.newWorkView(ctx), e, false)
	if retired, recovered := retiredRetry(c, e); recovered {
		s.putWork(ctx, retired)
		return
	}
	switch why {
	case "":
	case "offline", "todo state unavailable":
		before := e
		at := now.Add(time.Minute).UTC() // try again when it is back
		e.WakeAt, e.Work.WakeAt = &at, at
		if before.Work.CI != nil {
			s.replaceCI(before, e)
		} else {
			s.putWork(ctx, e)
		}
		return
	default:
		s.logf("work %s/%s: not woken: %s", k[0], short(k[1]), why)
		before := e
		clearWorkWake(&e)
		if before.Work.CI != nil {
			e.Work.CI = nil
			s.replaceCI(before, e)
		} else {
			s.putWork(ctx, e)
		}
		return
	}
	sw := s.triageSwitches(ctx)
	if e.Work.On == proto.WaitTransient {
		if !turnErrorTransient(c) && !s.invalidArgumentRecovers(ctx, c) {
			clearWorkWake(&e)
			s.putWork(ctx, e)
			return
		}
		if stopped, backup := s.stopTransientRetry(ctx, k[0], c, &e, s.triageCfg(ctx)); stopped {
			if upstreamInvalidArgument(c) {
				s.finishInvalidArgumentStop(ctx, v, k[0], c, &e)
				return
			}
			s.putWork(ctx, e)
			if backup && sw.transientOn() {
				s.tryGatewayFallback(ctx, k[0], c)
			}
			s.settleRateLimitStop(ctx, c, e)
			return
		}
	}
	if !sw.wakes(e.Work) && !(!sw.Enabled && sw.transientOn() && !e.Work.ResetsAt.IsZero() && s.protectedQuotaWait(ctx, k[0], c)) {
		before := e
		clearWorkWake(&e) // turned off since it was set
		if before.Work.CI != nil {
			e.Work.CI = nil
			s.replaceCI(before, e)
		} else {
			s.putWork(ctx, e)
		}
		return
	}
	if e.Work.CloseoutAsk == closeoutAskPending {
		s.sendCloseoutAsk(ctx, e, c, now)
		return
	}
	if e.Work.CI != nil {
		closed, _, err := s.ciClosedTodo(ctx, e.MachineID, e.SessionID, e.Work.CI.TodoProof, proto.WorkState{}, time.Time{})
		if err != nil || closed {
			current := e
			if err != nil {
				at := now.Add(time.Minute).UTC()
				current.WakeAt, current.Work.WakeAt = &at, at
			} else {
				current.WakeAt, current.Work.WakeAt, current.Work.CI = nil, time.Time{}, nil
			}
			s.replaceCI(e, current)
			return
		}
	}
	if e.Work.CI != nil && e.Work.CI.Message != "" {
		_, guest, err := s.guestOf(ctx, e.MachineID, e.SessionID)
		if err != nil || guest {
			current := e
			at := e.Work.CI.FallbackAt
			if at.Before(now) {
				at = now.UTC()
			}
			current.Work.CI = nil
			current.WakeAt, current.Work.WakeAt = &at, at
			s.replaceCI(e, current)
			return
		}
		s.deliverCI(ctx, e, now)
		return
	}
	polled := e
	ciLine, handled := s.pollCI(ctx, polled, c, now)
	if handled {
		return
	}
	if ciLine != "" {
		var still bool
		e, still = s.workEntry(k)
		if !still || !sameCIWatch(polled, e) {
			return
		}
		if latest, why := s.workGuard(s.newWorkView(ctx), e, false); why != "" {
			return
		} else {
			c = latest
		}
	}
	pace := s.models().AcquireWorkerWake(ctx, k[0], c, e.Work.On == proto.WaitTransient && transientRateLimited(c), s.triageCfg(ctx), now)
	if pace.Action == assistantwire.ChannelPaceDefer {
		at := pace.RetryAt.UTC()
		e.WakeAt, e.Work.WakeAt = &at, at
		s.putWork(ctx, e)
		s.logf("work %s/%s: deferred by shared 429 %s until %s", k[0], short(k[1]), pace.Reason, at.Format(time.RFC3339))
		return
	}
	probeToken := pace.ProbeToken
	defer func() { s.models().ReleaseChannelProbe(ctx, k[0], c, probeToken) }()
	var text, kind, retryModel string
	switch {
	case !e.Work.ResetsAt.IsZero():
		if !s.limitStillDue(ctx, &e, c, now) {
			s.putWork(ctx, e)
			return
		}
		e.Retries++
		text, kind = prompts.RenderAgentLimitContinue(answerLanguage(s.hello(ctx).Locale)), "limit_continued"
	case e.Work.On == proto.WaitTransient:
		if s.softFailSuppressesRetry(ctx, k[0], c) {
			clearWorkWake(&e)
			e.Work.Line = ""
			s.putWork(ctx, e)
			s.logf("work %s/%s: auto-continue suppressed by softfail guard", k[0], short(k[1]))
			s.scheduleTaskTurnSettle(context.WithoutCancel(ctx), e.MachineID, e.SessionID) // a settle timer: disarmed by the stop
			return
		}
		e.Retries++
		text, kind = continueText, "continued"
		if runtimeStepDesync(c) {
			text = prompts.RenderRuntimeStepDesyncContinue(answerLanguage(s.hello(ctx).Locale),
				turnrecovery.DesyncTools(c.TurnError), turnrecovery.DesyncCollision(c.TurnError))
		} else if upstreamInvalidArgument(c) {
			if e.Retries == 2 {
				if retryModel = s.invalidArgumentModel(ctx, k[0], c); retryModel == "" {
					s.finishInvalidArgumentStop(ctx, v, k[0], c, &e)
					return
				}
			}
			text = prompts.RenderUpstreamInvalidArgumentContinue(answerLanguage(s.hello(ctx).Locale),
				turnrecovery.InvalidArgumentTools(c.TurnError), retryModel)
		}
		s.logf("work %s/%s: auto-continue: sending %q after a transient model error (attempt %d)", k[0], short(k[1]), text,
			e.Retries)
	case e.Work.On == proto.WaitExternal || e.Work.On == proto.WaitAgent:
		e.Wakes++
		wk := agentWake{Language: answerLanguage(s.hello(ctx).Locale), Attempt: e.Wakes, Wait: e.Work.Wait, Then: e.Work.Then}
		s.work.mu.Lock()
		if a, ok := s.work.approved[k]; ok && risky(e.Work.Then) && a.covers(&e.Work) {
			wk.Approved, wk.ApprovedByTask = a.then, a.task != "" // said yes to: the wake must not tell it to ask again
		}
		s.work.mu.Unlock()
		if a := e.Work.Agent; a != nil && s.agentStopped(v, *a) {
			wk.Agent = a.Label
			if as, ok := v.session(string(a.MachineID), string(a.SessionID)); ok {
				wk.AgentLine = clip(oneLine(as.LastText), 200)
			}
		}
		text, kind = renderWake(wk), "woke"
		if ciLine != "" {
			text = ciLine + "\n\n" + text
		}
	default:
		return
	}
	if ciLine != "" {
		if s.prepareCI(ctx, e, text) {
			if pending, ok := s.workEntry(k); ok {
				s.deliverCI(ctx, pending, now)
				probeToken = 0
			}
		}
		return
	}
	attempt, delivered, err := agentdelivery.DeliverWake(ctx, e, kind, now, kind == "continued" && transientRateLimited(c), c.Launcher,
		func() (db.SessionWork, bool) { return s.workEntry(k) },
		func(apply func(db.SessionWork, bool) (db.SessionWork, bool)) { s.putActiveWake(ctx, k, apply) },
		func(ctx context.Context, id string) error {
			if kind == "continued" {
				return s.sendModelRetry(ctx, e, text, retryModel)
			}
			return s.sendWorkText(ctx, k[0], c.SessionID, text, kind == "limit_continued", id)
		})
	if err != nil {
		s.logf("work %s/%s: %s: %v", k[0], short(k[1]), kind, err)
		return
	}
	if !delivered {
		return
	}
	probeToken = 0
	s.logf("work %s/%s: %s (%d)", k[0], short(k[1]), kind, attempt)
	s.workEvent(k[0], k[1], kind, map[string]any{"attempt": attempt, "after": now.Sub(e.TurnAt).Seconds()})
}

// continues: w's wake goes on with what the turn was doing ("Continue" after a transient error, or once a usage limit
// reset): the auto_continue switch's, not the wake switch's.
func continues(w proto.WorkState) bool { return w.On == proto.WaitTransient || !w.ResetsAt.IsZero() }

// limitStillDue: e's continue after a usage limit goes now, c being its session as read right before. Not when the
// CLI now says it goes on by itself (typing would cancel that): the wake is dropped. Not when the limit resets later
// than the wait was set for (the session says so now): it is set again for then. Either way e is changed.
func (s *Service) limitStillDue(ctx context.Context, e *db.SessionWork, c proto.Session, now time.Time) bool {
	if c.TurnErrorResumes {
		s.logf("work %s/%s: not continued: it goes on by itself after the usage limit", e.MachineID, short(e.SessionID))
		e.WakeAt, e.Work.WakeAt = nil, time.Time{}
		return false
	}
	if reset, ok := usageLimitReset(c); ok && reset.After(now) {
		at := limitContinueAt(reset, now)
		e.WakeAt, e.Work.WakeAt, e.Work.ResetsAt = &at, at, reset
		e.Work.Line = turnrecovery.LimitLine(s.lang(ctx), reset, false, now, s.location(ctx))
		s.logf("work %s/%s: the usage limit resets at %s now: continued then", e.MachineID, short(e.SessionID), reset.UTC().Format(time.RFC3339))
		return false
	}
	return true
}

// cardsUp are the manager's cards the hub has up now, by id (none when it cannot say).
func (s *Service) cardsUp(ctx context.Context) map[string]proto.Interaction {
	var res struct {
		Interactions []proto.Interaction `json:"interactions"`
	}
	out := map[string]proto.Interaction{}
	if err := s.call(ctx, DeviceAll, DeviceInteractionsList, map[string]any{}, &res); err != nil {
		s.logf("work: the hub's cards: %v", err)
		return out
	}
	for _, ix := range res.Interactions {
		if ix.ToolName == workCardTool {
			out[ix.ID] = ix
		}
	}
	return out
}

// cardBack is e's card put back (its turn still waits; nil when not now), and whether e keeps it meanwhile (false: past
// its day, the turn went on, or its session is gone). Only the agent going on ends the card: working again, or a later
// turn. A card still waits for its answer when the session was looked at (as one the hub kept up does), and is kept
// for a later tick while its machine or session is not back as it was — right after a hub restart the nodes reconnect
// and report their sessions over the next seconds, a node that restarted too before it has read the transcripts —
// unless the session stays missing from its machine's list (cardSessionGone).
func (s *Service) cardBack(v *workView, e db.SessionWork, now time.Time) (*proto.Interaction, bool) {
	if e.Work.By == workByConversationReply || e.Work.By == workByModel || now.After(e.TurnAt.Add(workCardTTL)) || len(e.Work.Questions) == 0 {
		return nil, false
	}
	c, why := s.workGuard(v, e, true)
	if s.cardSessionGone(e, why, now) {
		return nil, false
	}
	switch why {
	case "", "looked at in herdr":
		ix := workCard(e.MachineID, c, e.Work, e.InteractionID)
		return &ix, true
	case "task done":
		return nil, false
	case "moved on":
		if wentOn(c, e) {
			return nil, false
		}
	}
	return nil, true
}

// wentOn: c went on from e's turn — it works again, or a later turn ended. A session that reads older than the turn
// (a node that has not read its transcript yet) did not.
func wentOn(c proto.Session, e db.SessionWork) bool {
	return c.Status == proto.StatusWorking || c.UpdatedAt.After(e.TurnAt.Add(2*time.Second))
}

// workCardGoneAfter is how long a card's session may be missing from its machine's list, the machine up and listing,
// before the card goes: longer than a node, its engine's bridge or the engine itself takes to come back and list it.
var workCardGoneAfter = 10 * time.Minute

// cardSessionGone: e's session has been missing from its machine's list (why "gone": the machine is up and said what
// it lists) for workCardGoneAfter (#6709). A card nobody can answer there any more (deleted, or listed under another
// id: a Paseo fork before #6709) does not stay among what needs the user for a day. Listed again, or the machine away
// (it says nothing then), the wait starts over.
func (s *Service) cardSessionGone(e db.SessionWork, why string, now time.Time) bool {
	id := e.InteractionID
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	s.work.init()
	if why != "gone" || id == "" {
		delete(s.work.gone, id)
		return false
	}
	since, ok := s.work.gone[id]
	if !ok {
		if len(s.work.gone) > 1000 { // the cards of sessions that came back or were answered meanwhile
			clear(s.work.gone)
		}
		s.work.gone[id] = now
		return false
	}
	return now.Sub(since) >= workCardGoneAfter
}

// cardTick: k's card is past its day, its turn went on (a turn_started the manager missed while it was away), or its
// session is gone (cardSessionGone): it goes, and the hub withdraws it when the snapshot no longer has it. One read
// back and not out yet is put back out.
func (s *Service) cardTick(ctx context.Context, v *workView, k [2]string, now time.Time) {
	e, ok := s.workEntry(k)
	if !ok || e.InteractionID == "" {
		return
	}
	if c, listed := v.session(k[0], k[1]); listed {
		if retired, recovered := retiredRetry(c, e); recovered {
			s.putWork(ctx, retired)
			return
		}
	}
	s.work.mu.Lock()
	_, out := s.work.cards[e.InteractionID]
	s.work.mu.Unlock()
	var drop, gone bool
	if out {
		c, why := s.workGuard(v, e, true)
		gone = s.cardSessionGone(e, why, now)
		drop = now.After(e.TurnAt.Add(workCardTTL)) || why == "task done" || why == "moved on" && wentOn(c, e) || gone
	} else {
		ix, keep := s.cardBack(v, e, now)
		if ix != nil {
			s.work.mu.Lock()
			current, exists := s.work.entries[k]
			if exists && current.InteractionID == ix.ID {
				s.work.cards[ix.ID] = *ix
			}
			s.work.mu.Unlock()
			s.publishSoon()
			return
		}
		drop = !keep
	}
	if !drop {
		return
	}
	s.work.mu.Lock()
	delete(s.work.cards, e.InteractionID)
	if since := s.work.gone[e.InteractionID]; !since.IsZero() && now.Sub(since) >= workCardGoneAfter {
		gone = true // cardBack's reason for one not out
	}
	delete(s.work.gone, e.InteractionID)
	s.work.mu.Unlock()
	if !out {
		s.recordEnd(e.InteractionID, "cancelled", nil) // never put back up: nothing else ends it in the history
	}
	if gone {
		s.logf("work %s/%s: card %s withdrawn: the session is no longer on its computer", k[0], short(k[1]), e.InteractionID)
		s.workEvent(k[0], k[1], "withdrawn", map[string]any{"by": "gone"})
	}
	e.InteractionID, e.Work.InteractionID = "", ""
	s.putWork(ctx, e)
}

// backfillWork triages turns that ended unseen while the manager could not hear of them (unread, within a day), a
// few per pass.
func (s *Service) backfillWork(ctx context.Context, v *workView, now time.Time) {
	n := 0
	settle := settleOf(s.triageCfg(ctx))
	full := s.workOn(ctx) // off: only the turns a transient error ended (transient_retry)
	for _, d := range v.machines() {
		if !d.Reachable {
			continue
		}
		for _, c := range v.listedSessions(d.ID) { // an archive row is offline: never unread
			if n >= 3 {
				return
			}
			transient := turnErrorTransient(c)
			mechanical := transient || s.protectedQuotaWait(ctx, d.ID, c) || s.invalidArgumentRecovers(ctx, c)
			stateOK := c.State == proto.StateUnread || (c.State == proto.StateIdle && turnrecovery.CanBackfillIdle(c, mechanical))
			if c.HiddenByDirectory() || (c.Assistant && !mechanical) || !stateOK ||
				(c.Work != nil && !turnrecovery.PrematureDoneForLateTransient(c, c.Work, transient)) ||
				now.Sub(c.UpdatedAt) > workBackfill || now.Sub(c.UpdatedAt) < settle || (!full && !mechanical) {
				continue
			}
			k := [2]string{d.ID, c.SessionID}
			s.work.mu.Lock()
			tried, ok := s.work.tried[k]
			e, had := s.work.entries[k]
			retired := had && workRetiredForTurn(e.Work, c.UpdatedAt)
			premature := had && turnrecovery.PrematureDoneForLateTransient(c, &e.Work, transient)
			alreadyTriaged := had && sameTurn(c, e.TurnAt) && (e.Work.Phase != "" || e.Work.By != "") && !premature
			s.work.mu.Unlock()
			if retired || alreadyTriaged {
				// A retired turn (a detached retry, retireDetachedRetry) or already-triaged turn (including
				// assistant rows whose Work is hidden from workOf) is never triaged again. Checked here, not only in
				// triageTurn: a goroutine that starts after a new turn ends the retirement would triage this old snapshot,
				// hold the session's triage, skip the new turn's triage and then drop its own as stale.
				continue
			}
			if ok && sameTurn(c, tried.turn) && now.Sub(tried.at) < workRetryTriage && !premature {
				continue // tried on this turn a moment ago (a failed model call is not retried every pass)
			}
			n++
			go s.triageTurn(context.WithoutCancel(ctx), s.newWorkView(ctx), d.ID, c) // a model call each: the wakes do not wait
		}
	}
}

// sampleWork records how many sessions are in each state now (for the stats: "Unread" over time).
func (s *Service) sampleWork(v *workView) {
	counts := map[string]any{}
	for _, d := range v.machines() {
		for _, c := range v.listedSessions(d.ID) { // an archive row is offline: never counted
			if c.HiddenByDirectory() || c.Assistant || c.State == proto.StateOffline {
				continue
			}
			n, _ := counts[c.State].(int)
			counts[c.State] = n + 1
		}
	}
	s.workEvent("", "", "sample", counts)
}

// httpsLink: u is an http(s) link worth putting on a card.
func httpsLink(u string) bool {
	p, err := url.Parse(strings.TrimSpace(u))
	return err == nil && (p.Scheme == "https" || p.Scheme == "http") && p.Host != ""
}
