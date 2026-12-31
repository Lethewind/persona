package assistant

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/bgjob"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/delivered"
	"github.com/nwverse/persona/server/internal/assistant/deliveryverify"
	"github.com/nwverse/persona/server/internal/assistant/leaderdown"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- the supervision message ----

// inboxReminderReader supplies the Inbox state supervision rechecks before delivering a reminder.
type inboxReminderReader interface {
	remindersEnabled(context.Context) bool
	taskReceivesReminder(Todo, *prompts.SuperviseInbox) bool
	eventUnhandled(context.Context, string) bool
}

// superviseTool marks a queued supervision message (relayMsg.Tool).
const superviseTool = "supervise"

// hasPendingTurnSignalLocked reports whether pending already carries supervisequeue.SigReview or another turn-ending signal for todoID,
// so a pre-lock activeReviews snapshot never re-holds sigReport(done) after auto-review has finished.
func hasPendingTurnSignalLocked(pending map[string]superviseSignal, todoID string) bool {
	if _, ok := pending[todoID+"|"+supervisequeue.SigReview]; ok {
		return true
	}
	for _, other := range pending {
		if other.Todo == todoID && turnSignalKind(other) {
			return true
		}
	}
	return false
}

// sendDigest puts the due signals into their supervisors' conversations, one supervision message each: now, or queued
// behind its turn (a message still queued takes these in too). A signal goes to its task's leader, to the background
// supervisor for a task no leader supervises (made here on first use, supervise_background.go), or to the main
// conversation (digestTo, supervise_leader.go); while no main conversation is set, what would go to it goes to the
// conversation that dispatched its task (routeTo). A signal that no longer holds (answered, done, reviewed meanwhile) is
// dropped.
func (s *Service) sendDigest(ctx context.Context) {
	b := &s.supervise
	b.digestMu.Lock()
	defer b.digestMu.Unlock()
	s.sendDigestLocked(ctx)
}

func (s *Service) sendDigestLocked(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	if err := s.restoreFailedStartBatches(ctx); err != nil {
		s.logf("supervise: could not restore deferred failed starts: %v", err)
	}
	s.revalidateFailedStartDeferrals(ctx)
	s.recheckOutageHolds(ctx, time.Now())
	b := &s.supervise
	if err := s.ensureTodosLoaded(ctx); err != nil {
		s.retrySupervisionSoon()
		return
	}
	settled := s.reconcileStops(ctx)
	s.restoreSupervisePending(ctx)
	reviewer := s.prepareIndependentReviewer(ctx)
	b.routingMu.RLock()
	defer b.routingMu.RUnlock()
	digestPolicy := s.supervisionDigestPolicy(ctx)
	batch := digestPolicy.Batch
	cooldown := s.superviseTimings().routineCooldown()
	gating := digestPolicy.Enabled || batch > 0 || cooldown > 0 // a recipient's routine signals may be held (gateDigestBatches)
	if digestPolicy.Enabled {
		s.refreshPendingDigestPriority()
	}
	reviewFallback := codereview.BudgetLimits(s.reviewConfig(ctx)).MaxDuration
	activeReviews := s.activeAutoReviewDeadlines(time.Now().UTC(), reviewFallback)
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	b.mu.Lock()
	if b.timer != nil {
		b.timer.Stop()
	}
	mode := s.supervisionMode(ctx)
	if mode == supervisionModeOff {
		// Switched off while this digest waited for its turn: nothing is taken out of the gather, and the withdrawal
		// empties it.
		b.mu.Unlock()
		s.syncAutoSupervision(ctx)
		return
	}
	if mode == supervisionModeOutcomes && slices.ContainsFunc(slices.Collect(maps.Values(b.pending)), func(g superviseSignal) bool {
		return !supervisionSignalAllowed(mode, g)
	}) {
		// Switched to outcomes while this digest waited: its withdrawal takes the routine signals out first.
		b.mu.Unlock()
		s.syncAutoSupervision(ctx)
		b.mu.Lock()
	}
	b.timer, b.timerAt = nil, time.Time{}
	if !settled {
		s.retryDigestLocked(s.superviseTimings().urgent)
	}
	b.syncBatchInterval(batch)
	if !b.pendingLoaded {
		s.retryDigestLocked(s.superviseTimings().urgent)
		b.mu.Unlock()
		return
	}
	now := time.Now()
	b.retiring.Retry(now, s.superviseTimings().urgent, s.retirePending, s.armDigestLocked)
	withReviewDeadline := func(g superviseSignal) (superviseSignal, bool) {
		if g.Kind == sigReport && g.Report == upReportDone && !hasPendingTurnSignalLocked(b.pending, g.Todo) {
			until, active := activeReviews[g.Todo]
			g.NotBefore = maxTime(g.NotBefore, until)
			return g, active
		}
		return g, false
	}
	list := supervisequeue.Gather(b.pending, &b.saving, now, func(g superviseSignal) time.Time { return g.retrySave }, func(g superviseSignal) {
		s.relays.startInflight()
		go s.retryCheckpoint(g)
	}, withReviewDeadline)
	waitForSchedule, scheduled := digestPolicy.wait(now, b.last, list, s.superviseTimings())
	if !scheduled || waitForSchedule > time.Second {
		s.scheduleDigestLocked(now)
		b.mu.Unlock()
		return
	}
	blocked := func(g superviseSignal) bool {
		return !g.retrySave.IsZero() || signalNotBeforePending(g, now) || gating && supervisionBatchDeferred(g, now, digestPolicy.Enabled)
	}
	list = slices.DeleteFunc(list, blocked)
	if len(list) == 0 {
		s.scheduleDigestLocked(now)
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	here := s.settings(ctx)
	gone := map[string]bool{} // conversations other than the main one that cannot be told now, as this digest found them
	there := func(to string) bool {
		if _, seen := gone[to]; !seen {
			if to == here.BackgroundSupervisor {
				// One just started, or whose machine has not listed yet, is there: its message queues (backgroundThere).
				gone[to] = !s.backgroundThere(ctx, here, to)
			} else {
				c, ok := s.session(ctx, s.directionMachine(ctx, here, to), to)
				gone[to] = !ok || !c.Assistant
			}
		}
		return !gone[to]
	}
	// Without main, deliver only to an available dispatcher (#10126).
	waits := map[string]bool{}
	for _, g := range list {
		if here.MachineID == "" || here.Main == "" && !s.toldWithoutMain(ctx, here, g, there) {
			waits[g.id()] = true
		}
	}
	b.mu.Lock()
	line := supervisequeue.WaitingLog(&b.noMainSince, &b.noMainLogged, now, superviseNoMainLogEvery, len(waits), here.Main != "")
	if len(waits) > 0 {
		s.retryDigestLocked(s.superviseTimings().urgent)
	}
	b.mu.Unlock()
	if line != "" {
		s.logf("%s", line)
	}
	if len(waits) == len(list) {
		return
	}
	activeReviews = s.activeAutoReviewDeadlines(time.Now().UTC(), reviewFallback)
	b.mu.Lock()
	list, held := supervisequeue.TakeDue(b.pending, waits, withReviewDeadline, blocked, func(g superviseSignal) superviseSignal {
		if isStop(g) {
			g.To = s.stopRoute(here, g)
		}
		g.hold = g.hold.Take(now)
		return g
	})
	if len(list) == 0 {
		if len(held) > 0 {
			s.scheduleDigestLocked(now)
		}
		b.mu.Unlock()
		return
	}
	b.pending = held
	// Until the batch is marked sent below, the queue refuses its keys as taken: a signal raised again meanwhile is
	// refused as it is once this digest is done (#17838). Every return clears what it did not mark; taken is never
	// persisted, so a restart in between leaves nothing behind.
	b.init()
	release := supervisequeue.ClaimBatch(b.taken, list, signalIdentity)
	defer func() {
		if release != nil {
			b.mu.Lock()
			release(nil, nil)
			b.mu.Unlock()
		}
	}()
	prev := b.last
	b.last = now
	b.mu.Unlock()
	if f := s.digestTakenHook; f != nil {
		f()
	}
	if gating || len(held) > 0 {
		defer s.schedulePendingSupervision() // an early return must not strand another batch or held outage signal
	}
	list = s.screenMechanicalSignals(ctx, list, now, prev)
	if len(list) == 0 {
		return
	}
	web := s.webBase(ctx)
	groups := map[string][]superviseSignal{}
	var order []string
	leaders := map[[2]string][]superviseSignal{} // leader agent (machine, session) → the signals of its workers (task_leader.go)
	var leaderOrder []TodoAgent
	var wait, suppressed []superviseSignal // wait: no main conversation; suppressed: deferred to breaker backoff expiry
	s.rehomeLeaderlessWorkers(ctx)         // a worker whose leader's task closed gets a supervisor that can act, before routing
	var lostBackground string
	if s.backgroundNeeded(ctx, here, list) {
		// A missing or outgrown reviewer cannot take new work. Recover its queue before retrying.
		id, was := s.ensureBackground(ctx)
		if id != reviewer {
			reviewer = ""
		}
		if id != "" {
			here = s.settings(ctx)
		}
		if lost := s.backgroundLost(ctx, was, cmp.Or(id, here.Main), web); len(lost) > 0 { // what waited for the one that is gone goes out with these
			list = mergeSignals(lost, list)
		}
		if id == "" {
			lostBackground = was
		}
	}
	var retry []superviseSignal
	ctx, list, retry = s.allStoppedBatch(ctx, list)
	if len(retry) > 0 {
		s.restoreDigest(retry, now, prev) // unknown is retried, never marked sent or told
	}
	if len(list) == 0 {
		return
	}
	b.mu.Lock()
	release(b.sent, list)
	release = nil
	b.last = now
	b.mu.Unlock()
	for _, g := range list {
		// Revalidate first. An unknown worker snapshot retries with its original address.
		if lostBackground != "" && g.To == lostBackground && g.Kind != sigAgentSendReplies {
			g.To = ""
		}
		if next := s.currentSupervisorSignal(g); next.To != g.To {
			s.replaceSupervisePending(g, next)
			g = next
		}
		original := g
		if lead, handled, reachable := s.leaderRoute(g); handled { // never digestTo: a session is no conversation
			if reachable {
				key := [2]string{lead.MachineID, lead.SessionID}
				if _, seen := leaders[key]; !seen {
					leaderOrder = append(leaderOrder, lead)
				}
				leaders[key] = append(leaders[key], g)
				continue
			}
			if g.Kind == sigAdmissionWait || g.todoV2Wake() || hasTodoDelivery(g) {
				entry, valid, retry := s.digestEntryChecked(ctx, g, web)
				if retry {
					wait = append(wait, g)
					continue
				}
				if !valid {
					s.ackSupervisePending([]superviseSignal{g})
					continue
				}
				g.Detail = entry.Detail
			}
			// Unreachable, not dropped: it becomes a decision for the conversation above the leader (escalateLeaderSignal),
			// which has its own delivery target below.
			worker := g
			g = s.escalateLeaderSignal(ctx, g)
			if g.Todo == "" { // nobody above it: restore both the durable outbox and this process's retry (#5732)
				if _, open := s.todoNow(worker.Todo); open && here.Main == "" {
					wait = append(wait, worker) // nobody above it since the check (toldWithoutMain): it waits as that one would
				} else {
					s.restoreDigest([]superviseSignal{original}, now, prev)
				}
				continue
			}
			g.Deliveries = worker.Deliveries
			s.replaceSupervisePending(original, g)
		}
		if s.independentFollowup(here, g) && (reviewer == "" || reviewer != here.BackgroundSupervisor || !there(reviewer)) {
			// Leave this exact signal in the durable outbox. Never run a routine review on Main's
			// model just because the independent launch is slow, unavailable, or being replaced.
			wait = append(wait, g)
			continue
		}
		to := s.routeTo(ctx, here, g, there)
		if to == "" { // no main conversation, and the one that dispatched it cannot be told either: it waits (#10126)
			wait = append(wait, g)
			continue
		}
		if to == here.BackgroundSupervisor && to != here.Main && g.Kind != sigAgentSendReplies {
			// An acknowledged stop cannot spend a second fallback after a restart.
			if g.Kind == sigAllStopped && g.Rewound.IsZero() && !g.Untold && s.toldTargetLocked(ctx, "", to, prompts.SuperviseEntry{}, g, time.Time{}) {
				s.ackSupervisePending([]superviseSignal{g})
				continue
			}
			to, g = s.applyBackgroundBreaker(ctx, here, to, g, time.Now())
			if to == "" {
				suppressed = append(suppressed, g)
				continue
			}
		}
		if _, ok := groups[to]; !ok {
			order = append(order, to)
		}
		if g.Kind == sigAsk {
			groups[to] = mergeSignals(groups[to], []superviseSignal{g})
		} else {
			groups[to] = append(groups[to], g)
		}
	}
	if gating {
		if digestPolicy.Enabled {
			order = s.gateDigestBatchesForPolicy(ctx, order, groups, now, digestPolicy, cooldown)
		} else {
			order = s.gateDigestBatches(order, groups, now, batch, cooldown)
		}
		b.mu.Lock()
		s.scheduleDigestLocked(now)
		b.mu.Unlock()
	}
	for key, list := range leaders {
		leaders[key] = s.screenFinalWakeSignals(ctx, list, now, prev)
	}
	for to, list := range groups {
		groups[to] = s.screenFinalWakeSignals(ctx, list, now, prev)
	}
	delivered := false
	for _, lead := range leaderOrder {
		delivered = supervisequeue.DispatchLeader(leaders[[2]string{lead.MachineID, lead.SessionID}], func(g superviseSignal) bool { return g.DecisionImageAskKey != "" }, signalTask, isStop, func(batch []superviseSignal) bool {
			return s.deliverToLeaderAgent(ctx, lead, batch, web, now, prev)
		}) || delivered
	}
	digestCtx := s.withDriftDigestBudget(ctx)
	for _, to := range order {
		sent := supervisequeue.Dispatch(groups[to], func(g superviseSignal) bool { return g.TaskResultID != "" || g.DecisionImageAskKey != "" }, func(batch []superviseSignal) bool {
			return s.deliverDigest(digestCtx, here, to, batch, web, now, prev, digestPolicy)
		})
		if sent {
			delivered = true
			s.toldRecipient(to, now) // its next routine signals wait out the cooldown (#11614)
		}
	}
	supervisequeue.FinishBatch(&b.mu, &b.last, now, prev, delivered, gating, len(order), wait, suppressed, s.restoreDigest)
}

func (s *Service) stopRoute(cfg Settings, g superviseSignal) string {
	return g.hold.ResolveRoute(g.To, cfg.BackgroundSupervisor, s.backgroundOn(cfg) && cfg.BackgroundSupervisorMachineID == cfg.MachineID)
}

// routeTo is the conversation signal g goes to: where digestTo sends it, the main conversation instead of one that
// cannot be told now (there), and while no main conversation is set, the conversation that dispatched its task
// (dispatcherOf, #10126). "" when none of them can be told, or when an Inbox/archived/deleted side assignment waits
// for handover (#5420). An unavailable assigned leader likewise keeps its queue instead of moving work to main.
func (s *Service) routeTo(ctx context.Context, here Settings, g superviseSignal, there func(string) bool) string {
	to := s.digestTarget(ctx, here, g)
	if (g.matterWake() || g.BgJob != nil || g.Kind == sigAgentSendReplies || g.TaskResultID != "") && g.To != "" {
		return to // retain an unavailable sender's wake independently of its to-do's route
	}
	if t, ok := s.todoNow(g.Todo); ok && t.Supervision != nil && t.Supervision.Assigned() &&
		(to == t.Supervision.Supervisor || to == "") {
		return to // an unavailable explicit recipient keeps its queue; it never silently falls back to main
	}
	if to == "" {
		if t, ok := s.todoNow(g.Todo); ok && t.Supervision != nil && s.sideDigestWaits(ctx, here, t.Supervision.Supervisor) {
			return "" // the same guard covers an unmarked legacy side assignment before its handover
		}
	}
	if g.Kind == sigAllStopped && to != "" && to != here.Main && to != here.BackgroundSupervisor {
		session, state, _ := s.sessionState(ctx, s.directionMachine(ctx, here, to), to)
		switch state {
		case sessionPresenceUnknown:
			return ""
		case sessionPresencePresent:
			if session.Assistant {
				return to
			}
		}
		to = here.Main
	}
	if to != here.Main && !there(to) {
		if s.independentFollowup(here, g) {
			return ""
		}
		to = here.Main
	}
	if to == "" {
		to = s.dispatcherOf(g.Todo, there)
	}
	return to
}

// toldWithoutMain: signal g can be told now while no main conversation is set: its task leader's agent takes it
// (leaderRoute: never the main conversation's); with that agent unreachable, the conversation above the leader does
// (supervisorAboveTask, the decision escalateLeaderSignal makes, routed as sendDigest routes it); or a conversation does
// (routeTo). A leader's signal with nobody above the leader to tell waits, as every signal did before (#5420).
func (s *Service) toldWithoutMain(ctx context.Context, here Settings, g superviseSignal, there func(string) bool) bool {
	if _, handled, reachable := s.leaderRoute(g); handled {
		if reachable {
			return true
		}
		t, ok := s.todoNow(g.Todo)
		if !ok {
			return true // its task went meanwhile: nothing is told of it
		}
		up, _ := s.supervisorAboveTask(ctx, t)
		return up != "" && s.routeTo(ctx, here, superviseSignal{Todo: g.Todo, Kind: sigDecide, To: up}, there) != ""
	}
	return s.routeTo(ctx, here, g, there) != ""
}

// Return the first reachable supervisor or origin conversation, excluding leader agent references.
func (s *Service) dispatcherOf(id string, there func(string) bool) string {
	t, ok := s.todoNow(id)
	if !ok {
		return ""
	}
	var sup string
	if t.Supervision != nil {
		sup = t.Supervision.Supervisor
	}
	for _, c := range []string{sup, t.Origin} {
		if _, _, ref := parseLeaderRef(c); c != "" && !ref && there(c) {
			return c
		}
	}
	return ""
}

// Deliver or durably queue the batch, restoring the previous send time on failure.
func (s *Service) deliverDigest(ctx context.Context, here Settings, to string, list []superviseSignal, web string, now, prev time.Time,
	policies ...supervisionDigestPolicy) bool {
	digestPolicy := s.supervisionDigestPolicy(ctx)
	if len(policies) > 0 {
		digestPolicy = policies[0]
	}
	// Drain earlier input even when this batch fails revalidation.
	if s.queuedFor(to) > 0 {
		s.drainIfIdle(ctx, here.MachineID, to)
	}
	b := &s.supervise
	list = s.gateFailedStartBatches(ctx, to, list, now, prev)
	if len(list) == 0 {
		return false
	}
	s.remedyGoesTo(to, list)
	entries, kept, moot := s.selectDigestEntries(ctx, list, web, now, prev, false)
	s.discardFailedStartBatches(ctx, moot, now)
	if len(entries) == 0 {
		s.ackSupervisePending(moot)
		return false
	}
	for i := range kept {
		if kept[i].Kind == sigAllStopped {
			kept[i].To = to
			kept[i].hold = kept[i].hold.RememberRoute(to, here.BackgroundSupervisor)
			if t, ok := s.todoNow(kept[i].Todo); ok && t.Supervision.Assigned() {
				kept[i].Recipient = t.Supervision.SupervisorSource + ":" + t.Supervision.Supervisor
			}
		}
		if s.noMainOriginFallback(here, to, kept[i]) {
			kept[i].OriginOnly = true // persist the route's lack of acceptance authority with the signal itself
		}
	}
	toMachine := s.directionMachine(ctx, here, to)
	if slices.ContainsFunc(kept, supervisionSignalNeedsRevalidation) && s.digestDirectBlocked(ctx, toMachine, to, kept, now) {
		var reval []superviseSignal
		entries, kept, reval = supervisequeue.Queueable(entries, kept, supervisionSignalNeedsRevalidation, func(g superviseSignal) (string, bool, bool) {
			return g.Todo, g.Kind == sigAgentSendReplies, supervisequeue.AgentSendReplyCovered(g.Kind)
		})
		if len(reval) > 0 {
			s.restoreDigest(reval, time.Time{}, prev)
		}
	}
	entries, kept = s.screenModelSupervision(ctx, to, entries, kept, now, prev)
	if len(entries) == 0 {
		s.ackSupervisePending(moot)
		return false
	}
	holds := kept
	if !s.tasks.judging.Enter("") {
		s.releaseFailedStartBatches(ctx, kept)
		s.restoreDigest(kept, now, prev)
		return false
	}
	defer s.tasks.judging.Add("", -1) // drain waits through rollback/ack of the reservation begun before Stop
	dir := supervisequeue.NewDirectionReserveTarget[superviseSignal](to)
	entries, kept, rollback, err := s.reserveBatch(ctx, entries, kept, now, digestDelivery, &holds, &dir)
	ackable := append(slices.Clone(moot), holds...)
	if err != nil {
		s.tasks.judging.LogErr(err, s.logf, "supervise: deduplication unavailable; retrying: %v")
		s.releaseFailedStartBatches(ctx, kept)
		s.restoreDigest(kept, now, prev)
		return false
	}
	if len(entries) == 0 {
		s.automaticParksTold(ctx, holds)
		s.ackSupervisePending(ackable) // already covered by the deduplication history
		s.applyReplyWakes(s.tasks.replyWaits.Delivered(replyNotices(holds), time.Now()))
		s.agentDecisionRepliesTold(ctx, holds)
		s.handoffResultsTold(ctx, holds)
		s.topicFollowupsTold(ctx, holds)
		s.tasks.turns.RememberTold(ctx, turnReceipts(holds)) // said the same within the window: told
		s.finishFailedStartBatches(ctx, to, nil, holds, now)
		b.mu.Lock()
		if b.last.Equal(now) {
			b.last = prev
		}
		b.mu.Unlock()
		return false
	}
	background := to != here.Main && to == here.BackgroundSupervisor // also scopes the per-task closeout grant
	delivered := kept
	ackKeys := map[[2]string]string{}
	for i, g := range kept {
		key, _ := digestFingerprint(entries[i], g)
		ackKeys[[2]string{g.id(), g.Key}] = key
	}
	accepted, enqueued := false, false
	var deliveryID string
	settled := supervisequeue.Excluding(holds, kept, signalIdentity)
	defer func() {
		if !accepted {
			rollback()
			s.releaseFailedStartBatches(ctx, dir.RetryOr(kept))
			return
		}
		if background {
			// Exclude only the no-main Origin fallback: it tells the dispatcher without making it the acceptance
			// authority. Older automatic background routes can have an empty To too and keep their grant (#5732).
			legacy := make([]superviseSignal, 0, len(kept))
			for _, g := range kept {
				if g.Kind != sigAgentSendReplies && !g.OriginOnly && !s.noMainOriginFallback(here, to, g) {
					legacy = append(legacy, g)
				}
			}
			s.rememberLegacyBackground(to, legacy)
		}
		confirmed := delivered
		if enqueued {
			confirmed = slices.DeleteFunc(slices.Clone(delivered), func(g superviseSignal) bool { return g.Kind == sigAllStopped })
		}
		if !enqueued && deliveryID != "" {
			for _, g := range confirmed {
				if g.Kind == sigAllStopped {
					g.deliveredID = deliveryID
					ackable = append(ackable, g)
				}
			}
		}
		s.ackSupervisePending(ackable)
		s.ackSupervisionDedupLocked(ctx, confirmed, ackKeys)
		if !enqueued && deliveryID != "" {
			s.retrySupervisionSoon()
		}
		s.applyReplyWakes(s.tasks.replyWaits.Delivered(replyNotices(holds), time.Now()))
		s.parkedDueTold(ctx, kept) // told for good: not again after a restart (parked.go)
		s.automaticParksTold(ctx, kept)
		s.estimateDueTold(ctx, kept)
		s.parkDecidedTold(ctx, kept)
		s.agentDecisionRepliesTold(ctx, kept)
		s.handoffResultsTold(ctx, kept)
		s.topicFollowupsTold(ctx, holds)
		s.tasks.turns.RememberTold(ctx, turnReceipts(holds)) // and how a turn ended: kept went, the rest of them was said the same within the window
		s.finishFailedStartBatches(ctx, to, kept, settled, now)
		s.noteDigestRoutineTodos(to, delivered, now, digestPolicy)
	}()
	if !s.supervisePendingDurably(dir.RetryOr(kept)) {
		// A daily parked summary is derived from the durable parking ledger, so reconstruction can present its next day
		// before that replacement reached the outbox. Persist it before sending, without letting an older summary replace
		// a newer pending one. The second check below still blocks the send if any outbox write failed (#5732).
		var pending map[string]superviseSignal
		if s.superviseOutbox().Read(ctx, func(_ map[string][]relayMsg, entries map[string]superviseSignal) { pending = maps.Clone(entries) }) {
			for _, g := range kept {
				if cur, ok := pending[g.id()]; g.Kind == sigParkedSummary && (!ok || !cur.At.After(g.At)) {
					s.queueSignal(g)
				}
			}
		}
	}
	if !s.supervisePendingDurably(dir.RetryOr(kept)) {
		// The initial outbox write failed or the exact stretch was replaced before this delivery. Restore the in-memory
		// retry and let restoreDigest retry persistence first; neither a direct send nor queue admission may be acknowledged.
		s.restoreDigest(dir.RetryOr(kept), now, prev)
		return false
	}
	s.attachDriftChecks(ctx, here, to, entries, kept)
	render := func(list []prompts.SuperviseEntry) string { return s.renderQueuedDigest(ctx, to, list) }
	queued := s.queuedDigestSignals(to)
	msg := digestRelayMsg(kept, now)
	managed := slices.ContainsFunc(kept, hasTodoDelivery)
	result := len(kept) == 1 && kept[0].TaskResultID != ""
	if result {
		// A recovered release of the same work can find the relay already admitted.
		msg.OnceID = relayMsgIDText(to, relayMsg{Tool: superviseTool}, kept[0].Key)
	}
	if len(queued) > 0 && !managed && !result && msg.DecisionImageRefs == "" &&
		!taskapp.RelayImageRefsPresent(queued, func(g superviseSignal) string { return g.DecisionImageAskKey }) &&
		!slices.ContainsFunc(queued, func(g superviseSignal) bool { return hasTodoDelivery(g) || g.TaskResultID != "" }) &&
		!slices.ContainsFunc(kept, supervisionSignalNeedsRevalidation) {
		// The last message may still wait in the queue: this one takes its place with both.
		recheckCtx := supervisequeue.WithQueuedNoticeBatch(ctx, turnSaidBatch(queued))
		all := mergeSignals(supervisequeue.MarkQueued(queued, func(g *superviseSignal) { g.queuedCopy = true }), kept)
		var allEntries []prompts.SuperviseEntry
		replace := true
		for i, g := range all {
			if e, ok, retry := s.digestEntryRecheck(recheckCtx, g, web, false); ok {
				if g.Kind == sigAsk {
					all[i].Cards = e.Asks
				}
				if all[i].DriftCheck != "" && (e.DriftCheck == "" || s.driftRecipientPolicyBlocked(ctx, to)) {
					e.DriftCheck = ""
					clearSignalDriftCheck(&all[i])
				}
				all[i].RenderedDetail = supervisequeue.ReceiptDetail(e)
				key, _ := digestFingerprint(e, all[i])
				ackKeys[[2]string{g.id(), g.Key}] = key
				allEntries = append(allEntries, e)
			} else if retry || g.Kind == sigPRMerged || g.Kind == sigParentCloseout || g.Kind == sigCoveredByDone {
				// A closeout receipt must match an entry rendered into the replacement text; one unread now waits apart.
				replace = false
				break
			}
		}
		msg.Text, msg.Urgent = render(allEntries), anyDecision(all)
		msg.Signals = encodeDigestSignals(all)
		if replace && s.replaceQueuedSupervise(to, msg) {
			delivered = all
			accepted, enqueued = true, true
			b.mu.Lock()
			b.setQueuedLocked(to, all)
			b.mu.Unlock()
			s.publish(ctx)
			if msg.failedStartWake() {
				s.drainIfIdle(ctx, toMachine, to)
			}
			return true
		}
	}
	msg.Text = render(entries)
	if managed {
		msg.TodoDeliveryID = relayMsgID(to, msg)
	}
	logSent := func() { // only once it went in or queued: a put-back told nobody
		if background {
			s.logf("supervise: %d signal(s) to the background supervisor %s", len(entries), short(to))
		} else if to != here.Main {
			s.logf("supervise: %d signal(s) to conversation %s", len(entries), short(to))
		} else {
			s.logf("supervise: %d signal(s) to the main conversation", len(entries))
		}
	}
	c, ok := s.session(ctx, toMachine, to)
	msg.Interject = msg.Interject && !relaypriority.SuppressInterject(relaypriority.BoolPtrOn(s.settings(ctx).RelayNoInterruptOwnerTurn), s.a2aOwnerTurnActive(to, now), msg.Interject, msg.Owner)
	blocked := s.directRelayBlocked(ctx, toMachine, c, ok, to, msg)
	if blocked && slices.ContainsFunc(kept, supervisionSignalNeedsRevalidation) {
		if s.restoreDeferred(dir.RetryOr(kept), now, prev, supervisequeue.InTurn(c, ok, to)) {
			s.logf("supervise: %d signal(s) put back until conversation %s can take them", len(entries), short(to))
		}
		return false
	}
	if managed || blocked || result {
		if !s.queueDigest(to, msg, kept, now, prev, dir.RetryOr(kept)) {
			return false
		}
		logSent()
		accepted, enqueued = true, true
		s.publish(ctx)
		if ok {
			if c.Status != proto.StatusWorking && !c.Starting {
				s.drainRelays(toMachine, []proto.Session{c})
			} else {
				s.drainIfIdle(ctx, toMachine, to)
			}
		}
		return true
	}
	if slices.ContainsFunc(kept, func(g superviseSignal) bool { return g.Kind == sigAllStopped }) {
		deliveryID = relayMsgID(to, msg)
	}
	if err := s.tryDirectRelay(ctx, toMachine, to, &msg); err != nil {
		if relaySuppressed(err) {
			// Switched off since the digest was gathered: not delivered, not queued, not retried. The reservation is
			// released (the deferred rollback) and what is left of the outbox goes with the withdrawal.
			s.ackSupervisePending(ackable)
			return false
		}
		if s.refusedDirectRelay(ctx, toMachine, to, &msg, err) {
			s.ackSupervisePending(ackable)
			b.mu.Lock()
			for _, g := range kept {
				if isStop(g) {
					b.forgetToldLocked(g)
				}
			}
			b.mu.Unlock()
			return true // terminal refusal, with accepted still false so the reservation rolls back
		}
		s.logf("supervise: %v; queued", err)
		if supervisequeue.IsSteerTimeout(err) {
			relaypriority.MarkDecisionInterruptAttempted(kept,
				func(g superviseSignal) bool { return g.Kind == sigDecisionReply },
				func(g *superviseSignal) { g.InterruptAttempted = true })
		}
		if s.queueDigest(to, msg, kept, now, prev, dir.RetryOr(kept)) {
			logSent()
			accepted, enqueued = true, true
			s.publish(ctx)
			if !msg.LookAfter.IsZero() {
				s.drainAfter(toMachine, to, max(time.Until(msg.LookAfter), 0))
			} else {
				s.scheduleQueuedRetry(toMachine, to, err)
			}
		}
		return accepted
	}
	logSent()
	accepted = true
	if !msg.Interject { // an in-turn decision reply can pass an older supervision relay; keep that relay tracked
		b.mu.Lock()
		b.setQueuedLocked(to, nil)
		b.mu.Unlock()
	}
	return true
}

// Track the current queued digest under b.mu.
func (b *superviseBook) setQueuedLocked(to string, list []superviseSignal) {
	if len(list) == 0 {
		delete(b.queued, to)
		return
	}
	if b.queued == nil {
		b.queued = map[string][]superviseSignal{}
	}
	b.queued[to] = list
}

// Revalidation and delivery share the digest identity and owner-presence window.
func digestRelayMsg(kept []superviseSignal, now time.Time) relayMsg {
	return relayMsg{
		From: superviseTool, FromTitle: "督办", Tool: superviseTool, At: now.UTC(), Urgent: anyDecision(kept),
		Signals:           encodeDigestSignals(kept),
		DecisionImageRefs: taskapp.EncodeSignalImageRefs(kept, func(g superviseSignal) (string, string) { return g.Todo, g.DecisionImageAskKey }),
		Interject:         slices.ContainsFunc(kept, func(g superviseSignal) bool { return g.Kind == sigDecisionReply && !g.InterruptAttempted }),
	}
}

// Decide whether the destination requires queueing, including when its session is unavailable.
func (s *Service) directRelayBlocked(ctx context.Context, machine string, c proto.Session, listed bool, to string, msg relayMsg) bool {
	return !listed || c.Starting || s.logicalHistory().ConversationExecutionView(machine, to, c, false).SuppressDirectOrYield(msg.Interject || c.Status == proto.StatusWorking, func() bool { return s.convswitch().YieldsToPendingBatch(to) }) || supervisequeue.HoldForSession(&c, msg.Tool == superviseTool, msg.Continuation) ||
		s.relayReplacing(to) || s.relayHasUnresolvedSupervision(to) || !msg.fromPerson() && s.refusalClosesRow(machine, c) || s.logicalHistory().DirectionClearInProgress(ctx, machine, to) ||
		!msg.Interject && (c.Status == proto.StatusWorking || s.relayWaits(to, msg))
}

// Check the owner turn only for batches with entries that require revalidation.
func (s *Service) digestDirectBlocked(ctx context.Context, machine, to string, kept []superviseSignal, now time.Time) bool {
	c, listed := s.session(ctx, machine, to)
	msg := digestRelayMsg(kept, now)
	msg.Interject = msg.Interject && !relaypriority.SuppressInterject(relaypriority.BoolPtrOn(s.settings(ctx).RelayNoInterruptOwnerTurn), s.a2aOwnerTurnActive(to, now), msg.Interject, msg.Owner)
	return s.directRelayBlocked(ctx, machine, c, listed, to, msg)
}

func (g superviseSignal) deadlineWake() bool {
	return (g.Kind == sigStuck || g.Kind == sigStuckEscalated) && supervisequeue.OverdueSignal(g.Key)
}

// supervisionSignalNeedsRevalidation reports whether an untried signal must stay in pending for delivery-time
// revalidation rather than being persisted into a rendered queued relay.
func supervisionSignalNeedsRevalidation(g superviseSignal) bool {
	return g.deadlineWake() || g.matterWake() || g.Kind == sigAdmissionWait || g.Kind == sigParkContactDue || g.Kind == sigParkPRReviewDue || g.Kind == sigPRConflict || g.Kind == sigDraftPR || g.Kind == sigPREvent || g.Kind == sigDecisionReply || g.Kind == sigTopicFollowup ||
		g.Kind == sigAgentSendReplies ||
		g.Kind == sigNeedsUserExternalInfo && g.PREventID != "" ||
		g.Kind == sigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled"
}

// queueDigest queues msg, the message of signals kept, behind conversation to's turn; at is when sendDigest
// marked it as the last message and prev the last message before. When the relay queue can't be read nothing is
// queued (false): the signals wait again, no longer marked told (a newer one of the same task and kind keeps its
// place), the message still queued for it (supervise.queued) stays as it was, the last message is prev again (nothing went
// out), and the digest is tried again in the urgent gap, or later when the gap after prev has not passed yet.
func (s *Service) queueDigest(to string, msg relayMsg, kept []superviseSignal, at, prev time.Time, retrySignals ...[]superviseSignal) bool {
	restore := supervisequeue.FirstOrFallback(retrySignals, kept)
	tried := !msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero()
	if !tried && msg.TodoDeliveryID == "" && slices.ContainsFunc(kept, supervisionSignalNeedsRevalidation) {
		// Rendered relays cannot recheck PR facts, a source acknowledgment or a decision round. Keep untried signals
		// pending so the next dispatch revalidates them; deliverDigest releases the unaccepted dedup reservation.
		// Once tryDirectRelay has attempted the send, retain the exact rendered payload, OnceID, and attempt state in
		// the durable queue so reconciliation settles or retries under the same delivery identity (#12567).
		if msg.LookAfter.After(at) {
			restore = slices.Clone(restore)
			for i := range restore {
				if restore[i].NotBefore.Before(msg.LookAfter) {
					restore[i].NotBefore = msg.LookAfter
				}
			}
		}
		s.restoreDeferred(restore, at, prev, "")
		return false
	}
	wasInterject := msg.Interject
	msg.Interject = false // interject is never persisted in the relay queue
	b := &s.supervise
	msg.Signals = encodeDigestSignals(kept)
	n, err := s.queueRelayDurable(to, msg)
	if err == nil && n > 0 {
		b.mu.Lock()
		if !wasInterject {
			b.setQueuedLocked(to, kept)
		}
		b.mu.Unlock()
		return true
	}
	if relaySuppressed(err) {
		return false // switched off since the digest was gathered: nothing waits, and nothing is retried
	}
	s.logf("supervise: queue admission failed for %d signal(s): %v", len(restore), err)
	s.restoreDigest(restore, at, prev)
	return false
}

// mergeTwoSignals merges a newer signal g over an older signal cur with the same id().
func mergeTwoSignals(cur, g superviseSignal) superviseSignal {
	if g.Kind == sigAllStopped {
		if !supervisequeue.MayReplaceStop(g.Key, cur.Key, cur.PendingPredecessors, slices.Contains(g.PendingPredecessors, cur.Key)) {
			return cur
		}
		return g.mergeWait(cur)
	}
	if g.Kind == sigReport {
		g = joinReports(cur, g)
	}
	if g.Kind == sigInbox && cur.Key != g.Key {
		g = joinInbox(cur, g)
	}
	if g.Kind == sigOutageRecovery {
		g = joinOutageRecovery(cur, g)
	}
	if g.Recipient == "" && cur.Recipient != "" && cur.Key == g.Key &&
		(g.To == "" || g.To == cur.Recipient) &&
		(cur.To == "" || g.To == "" || cur.To == g.To) {
		g.Recipient = cur.Recipient
	}
	g = preserveIdleHandoff(cur, g).over(cur)
	g.P0 = g.P0 || cur.P0
	g.ParkWake = g.ParkWake || cur.ParkWake
	if g.digestUrgency == "" {
		g.digestUrgency = cur.digestUrgency
	}
	if g.DriftCheck == "" && cur.DriftCheck != "" && g.Key == cur.Key {
		g.DriftCheck = cur.DriftCheck
		g.DriftCheckRound = cur.DriftCheckRound
		g.DriftCheckReopenedAt = cur.DriftCheckReopenedAt
	}
	return g
}

// mergeSignals is a with b's signals over its own (one per task and kind), in a's order then b's.
func mergeSignals(a, b []superviseSignal) []superviseSignal {
	return supervisequeue.Merge(a, b, signalIdentity, mergeTwoSignals)
}

// replaceQueuedSupervise: a supervision message still waits in the queue: msg takes its place (true).
func (s *Service) replaceQueuedSupervise(to string, msg relayMsg) bool {
	return s.autoSupervisionOn(context.Background()) && s.superviseOutbox().Replace(context.Background(), to, supersedingDigest{s, to, msg})
}

// supersedingDigest is msg for the place of the supervision message that waits for to (relay.Replacement).
type supersedingDigest struct {
	s   *Service
	to  string
	msg relayMsg
}

// Blocked: a withdrawn, tried, or doubtful supervision relay still owns the outcome of its original send. drainRelays
// reconciles and removes it before a replacement can replay any of the same signals under a new message id (#5732).
func (r supersedingDigest) Blocked(m relayMsg) bool {
	return m.unresolvedSupervision() || m.Tool == superviseTool && r.s.relays.tries.InDoubt(relayMsgID(r.to, m))
}

func (r supersedingDigest) Over(m relayMsg) (relayMsg, bool) {
	return r.msg.replacing(m, time.Now()), m.Tool == superviseTool // it waited since then (relay_drain.go)
}

func (r supersedingDigest) Enter(pending map[string]superviseSignal) bool {
	signals, _ := decodeDigestSignals(r.msg.Signals)
	ackSupervisePendingLocked(pending, signals)
	return len(signals) > 0
}

// digestEntryChecked revalidates a signal before delivery. A paused follow-up can leave the digest because
// its durable outbox retains it for replay.
func (s *Service) digestEntryChecked(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	if s.externalRunFollowUpPaused(ctx, g) {
		return prompts.SuperviseEntry{}, false, false
	}
	return s.digestEntryForCurrentSignal(ctx, g, web)
}

// digestEntryForCurrentSignal checks whether a signal still applies independently of a delivery pause.
// A transient store failure returns retry=true so the signal is retained.
func (s *Service) digestEntryForCurrentSignal(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	if !g.Rewound.IsZero() {
		return s.rewoundEntry(ctx, g, web)
	}
	if g.matterWake() {
		st, _ := s.store().(truth.WakeReader)
		entry, deliver, retry := truth.WakeEntry(ctx, st, g.Todo, g.Kind, g.Key, g.To, s.settings(ctx).Main, answerLanguage(s.hello(ctx).Locale), truth.WakeOptions{Web: web, Route: s.JobRoute, Name: func(id string) string { return s.originDisplayName(ctx, s.settings(ctx), id) }})
		if g.Kind == truth.Unattended && s.parkedMatter(g.Todo, time.Now()) {
			return prompts.SuperviseEntry{}, false, false
		}
		return entry, deliver, retry
	}
	if g.BgJob != nil {
		return bgjob.DigestEntry(ctx, s, *g.BgJob, g.Kind, g.To, web)
	}
	if g.TaskResultID != "" || g.ordinaryTaskReview() {
		if current, err := s.taskResultSignalCurrent(ctx, g); !current || err != nil {
			return prompts.SuperviseEntry{}, false, err != nil
		}
	}
	if live, err := s.todoSignalLive(ctx, g); !live || err != nil {
		return prompts.SuperviseEntry{}, false, err != nil
	}
	if g.todoV2Wake() {
		return s.todoV2WakeDigestEntry(ctx, g, web)
	}
	if g.Kind == sigStaleTodo {
		return s.staleTodoDigestEntry(ctx, g, web)
	}
	if g.inboxForwardFailed() {
		return s.inboxForwardWakeEntry(ctx, g, web)
	}
	switch g.Kind {
	case sigAdmissionWait:
		return s.admissionWaitDigestEntry(ctx, g, web)
	case sigTodoReady:
		return s.todoReadyDigestEntry(ctx, g, web)
	case sigPRMerged:
		return s.prMergedDigestEntry(ctx, g, web)
	case sigParentCloseout:
		return s.parentCloseoutDigestEntry(ctx, g, web)
	case sigCoveredByDone:
		return s.coveredByDoneDigestEntry(ctx, g, web)
	case sigTopicFollowup:
		return s.topicFollowupDigestEntry(ctx, g, web)
	case sigCardlessWait:
		// P1-1: an unreadable acceptance book is not evidence of no card — restore and retry before any claim logic.
		if s.cardlessDigestShouldRetry(g) {
			return prompts.SuperviseEntry{}, false, true // acceptance book unreadable: restore and retry, never render on an unknown ledger
		}
		if valid, retry := s.completeCardlessClaim(ctx, g); !valid {
			return prompts.SuperviseEntry{}, false, retry
		}
	}
	e, ok, retry := s.digestEntryRecheck(ctx, g, web, false)
	if !ok && g.Kind == sigAsk && s.fleet.cards.WakeInFlight(g.Todo, g.To) {
		return prompts.SuperviseEntry{}, false, true
	}
	return e, ok, retry
}

// cardlessDigestShouldRetry reports that a stamped cardless claim's delivery-time revalidation could not run because
// the acceptance book could not be read. It covers both a pending review and an owner wait. Every other outcome (a
// card/worker now answers, or the claim still holds) is left to digestEntry, which re-runs the checks against a
// readable book.
func (s *Service) cardlessDigestShouldRetry(g superviseSignal) bool {
	t, ok := s.todoNow(g.Todo)
	if !ok || t.Supervision == nil {
		return false
	}
	if !cardlessClaimMatches(t, g) {
		return false // reviewed, replaced, or handed back meanwhile: moot, not a transient retry
	}
	told, known := cardlessClaimToldAt(t.Supervision, g)
	if !known || told == nil {
		return false // the marker is not committed yet; completeCardlessClaim owns that step
	}
	_, readable, _ := s.accept.Read(t.ID)
	return !readable
}

func (s *Service) admissionWaitDigestEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.todoNow(g.Todo)
	if !ok || t.Supervision == nil || t.DoneAt != nil || t.Cancelled() {
		return prompts.SuperviseEntry{}, false, false
	}
	holds, err := s.admissionWaitSignalHolds(ctx, t, g)
	if strings.HasPrefix(g.Key, "prerequisite-wait:") {
		holds, err = s.prerequisiteQueueSignalHolds(ctx, t, g), nil
	}
	if err != nil || !holds {
		return prompts.SuperviseEntry{}, false, err != nil
	}
	e := prompts.SuperviseEntry{ID: t.ID, Title: t.Title, Kind: g.Kind, Detail: g.Detail, DoneWhen: t.Supervision.DoneWhen,
		Round: t.Supervision.Round, Link: todoLink(web, t.ID), Quiet: t.Quiet}
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true, false
}

// todoReadyDigestEntry builds the supervision entry for a sigTodoReady signal, returning retry=true on transient
// repository-store read errors so the wake stays retryable after recovery.
func (s *Service) todoReadyDigestEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, ok := s.todoNow(g.Todo)
	if !ok || t.DoneAt != nil {
		return prompts.SuperviseEntry{}, false, false
	}
	prereqs, key, err := s.checkTodoAfterReadyRound(ctx, t)
	if err != nil {
		return prompts.SuperviseEntry{}, false, true
	}
	deliveredRound := false
	if key != g.Key {
		// A delivered advisory key (#29998) must be revalidated against the non-strict round; strict keys never use
		// this prefix. A strict wake whose key rotated is simply obsolete and drops as before.
		if !strings.HasPrefix(g.Key, delivered.KeyPrefix) {
			return prompts.SuperviseEntry{}, false, false
		}
		prereqs, key, err = s.checkTodoDeliveredRound(ctx, t)
		if err != nil {
			return prompts.SuperviseEntry{}, false, true
		}
		if key == "" || key != g.Key {
			return prompts.SuperviseEntry{}, false, false
		}
		deliveredRound = true
	}
	for i, p := range prereqs {
		dep, ok := s.todoBlockerPrerequisite(p.ID)
		prereqs[i].Summary = taskapp.PrerequisiteSummary(p.Reason, ok && dep.DoneAt != nil, dep.DoneReason)
	}
	e := prompts.SuperviseEntry{
		ID:       t.ID,
		Title:    t.Title,
		Kind:     sigTodoReady,
		DoneWhen: doneWhenOf(t),
		Link:     todoLink(web, t.ID),
		Quiet:    t.Quiet,
		Detail:   s.todoReadyDetail(ctx, t, prereqs),
		TodoReady: &prompts.SuperviseTodoReady{
			ResumeAgent:    todobook.TodoHasActiveAgent(t) && (t.WaitingAfter() || t.ParkedAfter()),
			PartOf:         t.PartOf,
			Notes:          clip(strings.TrimSpace(t.Notes), 2000),
			Satisfied:      prereqs,
			Delivered:      deliveredRound,
			NeedsAttention: slices.ContainsFunc(prereqs, prompts.SupervisePrerequisite.NeedsAttention),
		},
	}
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true, false
}

// digestEntry is signal g as the message lists it; false when it no longer holds, or cannot be told now.
func (s *Service) digestEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool) {
	e, ok, _ := s.digestEntryRecheck(ctx, g, web, false)
	return e, ok
}

func (s *Service) noticeTurnSource(ctx context.Context, g superviseSignal) (string, string, time.Time) {
	if !isTurnScopedReport(g) && (g.Handoff || !turnSignalKind(g)) {
		return g.Machine, g.Session, time.Time{}
	}
	t, _, _ := s.tasks.turns.Lookup(ctx, g.Todo)
	turn := supervisequeue.NewNoticeTurn([2]string{s.canonical(t.Machine), t.Session}, t.Work, t.At, t.State == turns.Done || t.State == turns.Interrupted)
	if t.Judged != nil {
		turn = turn.WithJudgedWork(t.Judged.Work)
	}
	if g.Kind == sigReport {
		return g.Machine, g.Session, turn.ReportWork(s.canonical(g.Machine), g.Session, g.At, signalTurnTime(g))
	}
	if sig := t.Signal; sig != nil && taskapp.TurnSignalMatches(sig.Kind, sig.Key, sig.Recipient, g.Kind, g.Key, g.Recipient, g.To) {
		turn = turn.WithStopReceipt(g.Key, [2]string{s.canonical(sig.Machine), sig.Session})
	}
	return turn.StopSource(g.Key, s.canonical(g.Machine), g.Session, g.Kind == sigIdle)
}

// digestEntryRecheck revalidates the open round of a tried decision reply under its original OnceID (#12567).
// Unreadable PR roles keep the wake queued rather than making it moot.
func (s *Service) digestEntryRecheck(ctx context.Context, g superviseSignal, web string, triedQueued bool) (prompts.SuperviseEntry, bool, bool) {
	if !g.Rewound.IsZero() {
		return s.rewoundEntry(ctx, g, web)
	}
	if g.matterWake() || g.BgJob != nil || g.todoV2Wake() || slices.Contains([]string{sigStaleTodo, sigAdmissionWait, sigTopicFollowup, sigTodoReady,
		sigPRMerged, sigParentCloseout, sigCoveredByDone}, g.Kind) {
		e, ok, retry := s.digestEntryForCurrentSignal(ctx, g, web)
		return e, ok, retry && g.queuedCopy
	}
	if g.inboxForwardFailed() {
		return s.inboxForwardWakeEntry(ctx, g, web)
	}
	switch g.Kind {
	case sigAcceptanceRecheck:
		return s.acceptanceRecheckDigestEntry(ctx, g, web)
	case sigAgentSendReplies:
		return s.agentSendRepliesDigestEntry(ctx, g, web, triedQueued)
	case sigOwnerWords: // without a task: a standing instruction for the leader's own direction (#29466)
		if g.Todo == "" {
			return prompts.SuperviseEntry{Kind: g.Kind, Title: s.originDisplayName(ctx, s.settings(ctx), g.To), Detail: g.Detail}, g.To != "", false
		}
	case sigLeaderDown: // direction-level launcher failure (#33594): no to-do
		if g.Todo == "" {
			name := cmp.Or(s.leaderNames(ctx, []string{g.RaisedBy})[g.RaisedBy], g.RaisedBy)
			ev := leaderdown.NewEvent(g.Report, g.To, g.RaisedBy, g.SpaceSlug, g.Machine, g.Session, g.Launcher, g.Key, g.Detail, g.At)
			return leaderdown.Entry(ev, leaderdown.NewInfo(false, "", "", name, g.SpaceSlug, s.noticePrivate(ctx, g.SpaceSlug, g.RaisedBy)), s.privateSpaceName(ctx)), true, false
		}
	case sigDirectionIdle: // direction-level, no to-do: one line in main that nothing will wake the direction (#33595)
		if s.noticePrivate(ctx, g.SpaceSlug, g.RaisedBy) { // a space it raised without could not be told: private
			return prompts.SuperviseEntry{Kind: g.Kind, Title: s.privateSpaceName(ctx), Detail: g.Kind}, g.To != "", false
		}
		return prompts.SuperviseEntry{Kind: g.Kind, Title: s.originDisplayName(ctx, s.settings(ctx), g.RaisedBy), Detail: g.Detail}, g.To != "", false
	}
	t, ok := s.todoNow(g.Todo)
	acceptedFeedback := g.Kind == sigInbox && g.Inbox != nil && g.Inbox.AfterAcceptance
	stuckKind := g.Kind == sigStuck || g.Kind == sigStuckEscalated // a failed start's is stored done (#1077)
	if !ok || t.Supervision == nil && g.Kind != sigFailed && g.Kind != sigReport && !g.Unreachable ||
		(t.DoneAt != nil || t.Cancelled()) && g.Kind != sigFailed && !acceptedFeedback && !stuckKind && !g.Unreachable {
		return prompts.SuperviseEntry{}, false, false
	}
	v := t.Supervision
	if v == nil {
		v = &Supervision{} // a failed start or reporting conversation has no ledger and grants no acceptance authority
	}
	if !triedQueued && s.relays.timings().routineSupervisionSuppressed(t, g, time.Now()) {
		return prompts.SuperviseEntry{}, false, false
	}
	if s.ownerCardSuppressesIdle(t, g) {
		return prompts.SuperviseEntry{}, false, false
	}
	if g.Rewound.IsZero() {
		if _, dealt := s.tasks.turns.SignalNotice(ctx, turnSaid(g), g.queuedCopy); dealt {
			return prompts.SuperviseEntry{}, false, false
		}
	}
	if g.Kind == sigReport && g.DeliveryAssociationPR != "" && s.deliveryAssociationResolved(ctx, t, g.DeliveryAssociationPR) {
		return prompts.SuperviseEntry{}, false, false
	}
	if at, ok := strings.CutPrefix(g.Key, "wait-until-dialog@"); g.Kind == sigReport && ok {
		when, _ := time.Parse(time.RFC3339Nano, at)
		if r := agentWaitReviewAt(t, when); r == nil || !r.AgentWait.WakeSentAt.IsZero() || r.AgentWait.LastError == "" {
			return prompts.SuperviseEntry{}, false, false
		}
	}
	if g.Kind == sigReport && strings.HasPrefix(g.Key, "missing-delivery-pr:") && !s.taskMissingDeliveryPR(ctx, t) {
		return prompts.SuperviseEntry{}, false, false
	}
	st := v.StateOf(t)
	if st == todobook.ReviewUserCheck {
		switch g.Kind {
		case sigOverdue, sigEstimateDue, sigAllStopped:
			return prompts.SuperviseEntry{}, false, false
		}
	}
	if park := v.Parking(); g.Kind == sigReport && park != nil && supervisequeue.StaleParkedReport(
		g.Key, g.LatestReportAt, park.At, g.Report == upReportQuestion || g.DeliveryAssociationPR != "",
		v.Progress != nil && v.Progress.At.After(park.At)) {
		return prompts.SuperviseEntry{}, false, false
	}
	var replyAsk acceptance.Ask
	if g.Kind == sigReport && strings.HasPrefix(g.Key, "promise:") && !s.outboundSignalHolds(ctx, g) {
		return prompts.SuperviseEntry{}, false, false
	}
	var estimateBrief *briefs.TaskBrief
	var outageRecoveryText, needs string
	switch g.Kind {
	case sigParkedSummary:
		r := v.Parking()
		wantTo := s.automaticParkSummaryTo(ctx, s.settings(ctx), t)
		if r == nil || r.Automatic == nil || g.Key != g.At.Format(time.DateOnly)+"|"+r.Automatic.Dependency || wantTo != g.To {
			return prompts.SuperviseEntry{}, false, false
		}
	case sigHandoffResult:
		h := v.HandoffResult()
		if h == nil || h.ID != g.Key {
			return prompts.SuperviseEntry{}, false, false
		}
		// Render through the existing review entry, with this receipt as the evidence.
		e := prompts.SuperviseEntry{ID: t.ID, Title: t.Title, Kind: supervisequeue.SigReview, Detail: handoffResultDetail(h),
			DoneWhen: v.DoneWhen, Round: v.Round, Link: todoLink(web, t.ID), Quiet: t.Quiet}
		s.setEntryTaskContext(ctx, t, web, &e)
		return e, true, false
	case sigFailed:
		if !g.Generation.IsZero() && !g.Remedying && (!t.FailedStart() || t.DoneAt.After(g.At) ||
			t.ReopenedAt != nil && t.ReopenedAt.After(g.At) || stuckHandledAt(v).After(g.At)) {
			return prompts.SuperviseEntry{}, false, false
		}
		if g.Remedying {
			// Notification batching never holds the remedy itself. If that remedy already succeeded or became a
			// final failure while this signal waited, its old remediable notification is moot; the final attempt,
			// when there is one, has its own generation and must not be discarded here.
			if t.DoneAt != nil || t.StartError != "" {
				return prompts.SuperviseEntry{}, false, false
			}
			if _, p, i, err := s.remedyOf(ctx, t.ID); err == nil {
				if r := p.Tasks[i].Start; r == nil || r.State != remedying {
					return prompts.SuperviseEntry{}, false, false
				}
			}
		}
	case sigStuck, sigStuckEscalated:
		if !s.stuckSignalHolds(ctx, g) {
			return prompts.SuperviseEntry{}, false, false // moving again, taken up, or another stretch by now
		}
	case sigDraftPR: // retired (#draft-pr-noise): old queued signals are moot and acknowledged
		return prompts.SuperviseEntry{}, false, false
	case sigDecisionReply:
		a, ok := s.accept.Ask(t.ID)
		if !ok || a.AgentReply == nil || !triedQueued && !g.queuedCopy && !a.AgentReply.ToldAt.IsZero() || a.ReplyKey() != g.Key || a.Stale(taskFacts(t)) {
			return prompts.SuperviseEntry{}, false, false
		}
		if a.AgentReply.Handled {
			if r := triageLatestReview(v); st != todobook.ReviewPending || r == nil || r.At.After(a.AskedAt) {
				return prompts.SuperviseEntry{}, false, false
			}
		} else if !a.AcceptedAt.IsZero() || a.Ended(taskFacts(t), "") {
			return prompts.SuperviseEntry{}, false, false
		}
		replyAsk = a
	case sigPRConflict:
		prURL := g.prConflictURL()
		if prURL == "" || t.PRURL != prURL && !slices.Contains(t.PRs, prURL) {
			return prompts.SuperviseEntry{}, false, false
		}
		p := todobook.PrFacts(t, prURL)
		if p == nil || p.URL != prURL || p.State != "open" || !p.Conflicts || p.HeadOID == "" ||
			g.Key != p.URL+"@"+p.HeadOID || !s.stagePRDelivers(ctx, t.ID, p.URL) ||
			v.ExternalPRConflictWoke(p.URL, p.HeadOID) {
			return prompts.SuperviseEntry{}, false, false // resolved, closed, unfollowed, reference-only, or already woken by external PR park
		}
	case sigPREvent:
		if !s.prEventSignalStillHolds(ctx, t, g) {
			return prompts.SuperviseEntry{}, false, false
		}
	case sigTimedOut:
		if st != reviewTimedOut {
			return prompts.SuperviseEntry{}, false, false
		}
	case supervisequeue.SigReview:
		if st != todobook.ReviewPending || v.HandoffResult() != nil || g.Recipient != "" && g.Recipient != v.Supervisor {
			return prompts.SuperviseEntry{}, false, false
		}
		if len(v.Reviews) > 0 {
			if o := v.Reviews[len(v.Reviews)-1].WatchObservation; o != nil {
				g.Detail = fmt.Sprintf("Watch observation (untrusted command output; a hit is not completion): exit %d, failures %d, error %s, summary %q. Reassess the task against its criteria.", o.Result.ExitCode, o.Failures, o.FailureMessage(), o.Result.Summary)
			} else if e := v.Reviews[len(v.Reviews)-1].Evidence; g.Detail == "" && e != nil && e.WakeOn != nil && e.WakeOn.Woke != nil {
				g.Detail = schedule.ParkWakeDetail(e.WakeOn)
			}
		}
		if detail := v.ParkDeploymentDetail(); detail != "" {
			g.Detail = detail
		}
		if g.externalPRReview() {
			r := v.ExternalPRWake()
			if r == nil || g.Key != reviewKey(v) {
				return prompts.SuperviseEntry{}, false, false
			}
			g.Detail = strings.TrimSpace(g.Detail + " " + r.ExternalPR.Detail(r))
		}
	case sigReviewNudge:
		if st != todobook.ReviewPending || v.HandoffResult() != nil {
			return prompts.SuperviseEntry{}, false, false
		}
	case sigNeedsYou:
		if t.Quiet {
			needs = supervisequeue.WaitingCards(s.fleet.cards.Views(), time.Now(), func(machine, session string) bool {
				_, linked := findActiveLinkedAgent(t, machine, session)
				return linked
			}, noticeAsk)
		}
		if needs == "" && (strings.HasPrefix(g.Key, "ask@") || !s.taskWaits(ctx, t)) {
			return prompts.SuperviseEntry{}, false, false
		}
		if !t.Quiet {
			s.supervise.mu.Lock()
			needs = cmp.Or(g.Ask, s.supervise.asks[t.ID])
			s.supervise.mu.Unlock()
		}
	case sigDecide:
		if g.Unreachable {
			// The leader could not be reached: the worker's own state is not what decides this (the leader's task is still open).
		} else if st != todobook.ReviewNeedsUser {
			return prompts.SuperviseEntry{}, false, false // decided meanwhile
		}
	case sigEscalated:
		// Older managers queued owner-facing cards as informational escalations.
		if len(g.Cards) != 0 || st != todobook.ReviewNeedsUser || ownerDecisionReturned(v) {
			return prompts.SuperviseEntry{}, false, false
		}
		a, readable, found := s.accept.Read(t.ID)
		pending := found && a.Open(taskFacts(t)) && a.AgentReply == nil && a.RecheckAt.IsZero()
		decision := supervisequeue.NewDecision(a.AskedAt, pending, a.MessageID, a.ForBriefing)
		if !readable || !decision.NeedsMain(g.DecisionAskedAt, g.At, g.Held) {
			return prompts.SuperviseEntry{}, false, !readable
		}
	case sigOverdue:
		if b, ok := s.tbriefs.OfTodo(s, t.ID); !ok || b.Overdue == nil || st == todobook.ReviewNeedsUser || st == todobook.ReviewParked {
			return prompts.SuperviseEntry{}, false, false // re-scoped, with the owner, or parked meanwhile
		}
	case sigEstimateDue:
		b, ok := s.tbriefs.OfTodo(s, t.ID)
		if !ok || !s.estimateDueCurrent(t, b, g.Key, g.queuedCopy) {
			return prompts.SuperviseEntry{}, false, false // completed, reviewed, re-scoped or already told meanwhile
		}
		estimateBrief = &b
	case sigAllStopped:
		fresh, holds := s.checkedAllStopped(ctx, t, g)
		if !holds {
			return prompts.SuperviseEntry{}, false, false // a member resumed or gained a wake/card while queued
		}
		g.Detail, g.Minutes = fresh.Detail, fresh.Minutes
		if note := breakerNote(g, answerLanguage(string(s.botLang(ctx)))); note != "" {
			if g.Detail != "" {
				g.Detail = note + "\n" + g.Detail
			} else {
				g.Detail = note
			}
		}
	case sigLoopNoop:
		if current, ok := s.nativeLoopNoopSignal(ctx, t); !ok || current.Key != g.Key {
			return prompts.SuperviseEntry{}, false, false
		}
	case sigNoProgress:
		if st != "" || !s.noProgressHolds(g) {
			return prompts.SuperviseEntry{}, false, false // progress came, or it was parked or reviewed, meanwhile
		}
	case sigForegroundStalled:
		if !slices.ContainsFunc(watchSignals(t, s.taskAgents(ctx, t), time.Now()), func(current superviseSignal) bool {
			return current.id() == g.id() && current.Key == g.Key
		}) {
			return prompts.SuperviseEntry{}, false, false // the quiet stretch ended while the alert waited for delivery
		}
	case sigIdle, supervisequeue.SigUnjudged, sigStalled:
		if g.JudgeDown {
			if turn, ok, _ := s.tasks.turns.Lookup(ctx, t.ID); ok && turn.Work.UTC().Format(time.RFC3339Nano) == g.Key &&
				turn.Judged != nil && turn.Judged.Err == "" {
				return prompts.SuperviseEntry{}, false, false
			}
		}
		if g.supervisorFollowUp() {
			for _, review := range v.Reviews {
				if !review.At.Before(g.At) {
					return prompts.SuperviseEntry{}, false, false
				}
			}
		}
		if g.reportedBlock() {
			if b := t.CurrentRuntimeBlock(); b == nil || blockKey(*b) != g.Key {
				return prompts.SuperviseEntry{}, false, false
			}
		}
		if st == todobook.ReviewParked || st == reviewClosing || st == reviewTimedOut || v.HandoffResult() != nil {
			return prompts.SuperviseEntry{}, false, false // a hold or its handoff result superseded the old stop
		}
	case sigOutageRecovery:
		current, agents, valid := s.outageHoldStillValid(ctx, g)
		if !valid {
			return prompts.SuperviseEntry{}, false, false // closed, reviewed, resumed, or recovered while held (#13158)
		}
		outageRecoveryText = s.renderOutageRecovery(ctx, current, agents, g.Outage)
	case sigCheck:
		if g.Report == checkNoProgressReport && st == todobook.ReviewParked {
			return prompts.SuperviseEntry{}, false, false // parked meanwhile: it waits on purpose (parked.go)
		}
	case sigParkContactDue, sigParkPRReviewDue:
		current := parkFollowUpSignals(t, time.Now())
		idx := slices.IndexFunc(current, func(fresh superviseSignal) bool { return fresh.Kind == g.Kind && fresh.Key == g.Key })
		if idx < 0 {
			return prompts.SuperviseEntry{}, false, false
		}
		g.Detail = current[idx].Detail
	case sigParkedDue:
		if _, current := parkedDueReminder(v.Parking(), g.Key); st != todobook.ReviewParked || !current || !currentUndispatchedPark(t, v.Parking()) {
			return prompts.SuperviseEntry{}, false, false // its agent works again, or it was reviewed again, meanwhile
		}
	case sigParkDecided:
		if r := v.DecidedPark(); r == nil || parkDecidedKey(r) != g.Key {
			return prompts.SuperviseEntry{}, false, false // told by another message meanwhile (a later decision's)
		}
	case sigOrphaned:
		if g.Orphan == orphanQueued {
			p, i, err := s.currentPlanAssignment(ctx, t)
			if err != nil || queuedStartWaits(t) || s.taskStartInFlight(t.ID) {
				return prompts.SuperviseEntry{}, false, false
			}
			if q, ok := queuedTaskOrphan(p.ID, p.Tasks[i], time.Now()); !ok || q.Key() != g.Key {
				return prompts.SuperviseEntry{}, false, false
			}
		}
		if g.WorkerSet != "" {
			if st != "" && st != todobook.ReviewRework {
				return prompts.SuperviseEntry{}, false, false
			}
			s.todos.mu.RLock()
			group := completedWorkerSets(s.todos.todos)[t.ID]
			s.todos.mu.RUnlock()
			if group.key() != g.WorkerSet {
				return prompts.SuperviseEntry{}, false, false
			}
		}
		if p := v.Parking(); p != nil && p.Handoff != nil || v.HandoffResult() != nil {
			return prompts.SuperviseEntry{}, false, false // an acknowledged handoff already explains the stop
		}
		if !strings.HasPrefix(g.Key, nodeRecoveryKeyPrefix) {
			if o, ok := s.orphans.Snapshot(t.ID); !ok || o.Key() != g.Key {
				return prompts.SuperviseEntry{}, false, false // an agent is back at it, or it is another stretch by now
			}
		}
	case sigRecovered:
		if st == reviewClosing || st == reviewTimedOut || st == todobook.ReviewUserCheck || st == todobook.ReviewPending {
			return prompts.SuperviseEntry{}, false, false // closed, timed out, or already waiting for review meanwhile
		}
	case sigUndecidable:
		if st != todobook.ReviewNeedsUser {
			return prompts.SuperviseEntry{}, false, false // decided or reviewed again meanwhile
		}
	case sigCardlessWait:
		// The pending claim is durable before its marker. Compare identities at Postgres precision so a restored
		// signal cannot acknowledge a newer review or owner wait, or be rejected merely for losing nanoseconds.
		told, known := cardlessClaimToldAt(v, g)
		if !cardlessClaimMatches(t, g) || !known || told == nil {
			return prompts.SuperviseEntry{}, false, false // reviewed, replaced, or not handed back yet, meanwhile
		}
		// Re-run the conditions that made the signal valid against current data: a card or active worker can have
		// appeared while the entry waited in a queued/batched digest, in which case the "no card" claim is stale and
		// must not be rendered (#12648 semantic review).
		if a, ok := s.accept.Ask(t.ID); ok && !a.Stale(taskFacts(t)) && a.AcceptedAt.IsZero() {
			return prompts.SuperviseEntry{}, false, false // an owner answer now stands
		}
		// taskAgents, like taskAgentsIn, omits a machine whose session list cannot be read; a machine that went
		// unreachable between the signal and delivery therefore still reads as stopped and the entry is delivered,
		// not dropped. That is the conservative direction (a nudge to review, never a false owner card), and the
		// watch-side cardlessAgentsReachable gate is what withholds the stamp while a machine is already unknown.
		if !cardlessWorkersStopped(s.taskAgents(ctx, t)) {
			return prompts.SuperviseEntry{}, false, false // a worker holds a card or went back to work meanwhile
		}
	case sigDeliveryHold:
		if !deliveryHoldStands(t, g) {
			return prompts.SuperviseEntry{}, false, false // reviewed, parked, delivered or held anew meanwhile
		}
	case sigRecheck:
		if a, ok := s.accept.Ask(t.ID); st != todobook.ReviewNeedsUser || !ok || !a.AcceptedAt.IsZero() || a.AgentReply != nil ||
			"recheck@"+a.AskedAt.UTC().Format(time.RFC3339Nano) != g.Key {
			return prompts.SuperviseEntry{}, false, false // answered, or asked again, meanwhile
		}
	case sigNeedsUserExternalInfo:
		if holds, err := s.needsUserExternalInfoStillHolds(ctx, t, g); !holds {
			return prompts.SuperviseEntry{}, false, err != nil // answered, superseded, or closed meanwhile; or its roles unread now
		}
	case sigOwnerPresent:
		if !s.ownerPresentStillHolds(t, g) {
			return prompts.SuperviseEntry{}, false, false // closed, card already active, or no longer waiting on owner
		}
	case sigInbox:
		_ = s.inboxReady(ctx) // the item's PRs now when the Inbox reads back; the ones the signal carries when it does not
		if g.Inbox == nil || !s.supervise.inboxReminders.remindersEnabled(ctx) {
			return prompts.SuperviseEntry{}, false, false // switch went off meanwhile
		}
		if sendable, err := s.inboxItemSendable(ctx, t, g.Inbox); err != nil {
			return prompts.SuperviseEntry{}, false, true // PR roles or visibility unreadable: keep and retry
		} else if !sendable {
			return prompts.SuperviseEntry{}, false, false // another task's PR or hidden after queueing
		}
		if !s.supervise.inboxReminders.taskReceivesReminder(t, g.Inbox) {
			if needsUserWakeEligible(t) && !s.agentSupervised(t) && g.Inbox.ToAgent != "unhandled" {
				// Task entered reviewNeedsUser while this inbox signal waited: deliver it as non-destructive external info
				// alongside the pending needs_user summary rather than silently dropping it (#13112).
				source, summary := prompts.FormatInboxExternalInfo(*g.Inbox)
				e := prompts.SuperviseEntry{
					ID:           t.ID,
					Title:        t.Title,
					Kind:         sigNeedsUserExternalInfo,
					DoneWhen:     v.DoneWhen,
					Round:        v.Round,
					Link:         todoLink(web, t.ID),
					Quiet:        t.Quiet,
					ExternalInfo: s.needsUserExternalInfoEntry(ctx, t, source, summary),
				}
				e.LastReview = s.lastReviewEntry(ctx, v)
				s.setEntryTaskContext(ctx, t, web, &e)
				s.briefEntry(ctx, t.ID, &e)
				return e, true, false
			}
			return prompts.SuperviseEntry{}, false, false // waits for the owner's decision (returned) or no longer eligible
		}
		if g.Inbox.ToAgent == "unhandled" && !s.supervise.inboxReminders.eventUnhandled(ctx, g.Key) {
			return prompts.SuperviseEntry{}, false, false // the source event was answered while its notice waited
		}
	}
	var asks []prompts.SuperviseAsk
	if g.Kind == sigAsk {
		if asks = s.heldAsks(t.ID, g.To); len(asks) == 0 {
			return prompts.SuperviseEntry{}, false, false // answered, or gone up a rung, meanwhile
		}
	}
	driftCheck := g.DriftCheck
	if driftCheck != "" && !triedQueued && !s.driftCheckStillValid(ctx, "", t, prompts.SuperviseEntry{}, g) {
		driftCheck = ""
	}
	if g.Kind == sigEscalated || g.Kind == sigLeaderStuck || g.Unreachable || g.Kind == sigStuckEscalated {
		seat, _ := s.activeSupervisor(ctx, v.Supervisor)
		if s.privateSupervisor(ctx, cmp.Or(g.SpaceSlug, seat.Space)) || (g.Kind == sigLeaderStuck || g.Unreachable && g.Recipient != "") && s.noticePrivate(ctx, g.SpaceSlug, g.RaisedBy) {
			return prompts.SuperviseEntry{ID: t.ID, Kind: g.Kind, Title: s.privateSpaceName(ctx), Detail: g.Kind, SupervisorGone: g.Unreachable}, true, false
		}
	}
	e := prompts.SuperviseEntry{ID: t.ID, Title: t.Title, Kind: g.Kind, Detail: g.Detail, Minutes: g.Minutes, DoneWhen: v.DoneWhen, Ask: needs,
		Round: v.Round, Link: todoLink(web, t.ID), Quiet: t.Quiet, DriftCheck: driftCheck, UserStopped: g.UserStopped}
	if g.Kind == sigOutageRecovery {
		e.Detail = ""
		e.OutageRecovery = outageRecoveryText
	}
	s.setEntryTaskContext(ctx, t, web, &e)
	if note := breakerNote(g, answerLanguage(string(s.botLang(ctx)))); note != "" && g.Kind != sigAllStopped {
		if e.Detail != "" {
			e.Detail = note + "\n" + e.Detail
		} else {
			e.Detail = note
		}
	}
	if estimateBrief != nil {
		e.Detail = prompts.RenderEstimateDue(prompts.EstimateDue{Language: answerLanguage(string(s.botLang(ctx))),
			Expected: estimateBrief.ExpectNow, Elapsed: g.Minutes})
	}
	if g.Kind == sigNeedsUserExternalInfo {
		e.Detail = ""
		e.ExternalInfo = s.needsUserExternalInfoEntry(ctx, t, g.ExternalSource, g.Detail)
		if g.PREventID != "" {
			// Keep the direct link and the complete, already bounded untrusted-content envelope.
			e.ExternalInfo.Source = g.ExternalSource
			e.ExternalInfo.Summary = g.Detail
		}
		e.LastReview = s.lastReviewEntry(ctx, v)
		s.briefEntry(ctx, t.ID, &e)
		return e, true, false
	}
	// The last review, shown only in a Fresh message (supervise_round.go): a decision reply's round confirms the decision
	// that review put to the owner.
	e.LastReview = s.lastReviewEntry(ctx, v)
	if g.Kind == sigDecisionReply {
		e.AgentReply = &prompts.DecisionAgentReply{Language: answerLanguage(string(s.botLang(ctx))),
			Machine: replyAsk.AgentReply.MachineID, Session: replyAsk.AgentReply.SessionID, Handled: replyAsk.AgentReply.Handled,
			Text: replyAsk.AgentReply.Text, Closeout: replyAsk.AgentReply.Closeout}
		return e, true, false // the reply's exact session is in AgentReply; no arbitrary last Agent is evidence
	}
	if a := v.AutoReview; g.Kind == supervisequeue.SigReview && a != nil && a.Round == v.Round && (a.State == autoClean || a.State == autoBlocking || a.State == autoFailed) {
		e.Review = &prompts.SuperviseReviewed{State: a.State, Count: a.Count, Blocking: a.Blocking, Findings: a.Findings, Error: a.Error,
			SameModelWarning: a.SameModelWarning, ReviewerModel: codereview.ReviewerDisplayLabel(a.Launcher, a.Model), WorkerModel: codereview.ReviewerDisplayLabel(a.WorkerLauncher, a.WorkerModel)}
	}
	s.briefEntry(ctx, t.ID, &e) // what was asked, in the owner's words (task_brief_digest.go)
	if g.Kind == sigEscalated {
		e.Recommend = g.Ask // the leader's recommendation (escalate)
		e.Held, e.HeldTimeout = g.Held, g.HeldTimeout
		e.Background = !s.supervisionRoleOf(ctx, v.Supervisor).IsLeader() && !s.sideSupervisor(ctx, v.Supervisor) // only the background supervisor escalates a task neither a leader nor a side conversation supervises
	}
	if g.Kind == sigDecide {
		e.Recommend = g.Ask // the task leader's recommendation
		e.LeaderGone = g.Unreachable && g.Recipient == ""
		e.SupervisorGone = g.Unreachable && g.Recipient != ""
	}
	if g.Kind == sigAsk {
		e.Asks, e.Decisions = asks, s.todoDecisionsContext(ctx, t.ID) // what was settled already, not to be gone against
	}
	if g.Kind == sigReport { // what it said is the report itself, not a reason in brackets
		e.Detail, e.Report, e.Said, e.Evidence, e.Step, e.Steps = "", g.Report, g.Detail, g.Evidence, g.Step, g.Steps
	}
	if g.Kind == supervisequeue.SigReview || g.Kind == sigReport && g.Report == upReportDone {
		binding, extra, primary := deliveryverify.ReportBinding(g.At, g.Key), "", g.DeliveryAssociationPR
		if g.Kind == supervisequeue.SigReview {
			binding = deliveryverify.ReviewBinding(reviewKey(v))
		} else {
			extra = strings.Join(append([]string{g.Detail}, g.Evidence...), "\n")
		}
		dctx, cancel := context.WithTimeout(ctx, deliveryverify.DigestBudget())
		report := ensureDeliveryEvidence(dctx, s, t, binding, extra, primary)
		cancel()
		e.DeliveryEvidence = deliveryverify.RenderSummary(report, string(s.botLang(ctx)))
	}
	if g.Kind == supervisequeue.SigUnjudged || g.Kind == sigOutageRecovery {
		work, err := time.Parse(time.RFC3339Nano, g.Key)
		if g.Outage != nil {
			for _, key := range g.Outage.TurnKeys {
				if candidate, parseErr := time.Parse(time.RFC3339Nano, key.Key); key.Kind == supervisequeue.SigUnjudged && parseErr == nil && candidate.After(work) {
					work, err = candidate, nil
				}
			}
		}
		if err == nil {
			e.Said, e.Evidence = s.completionFallbackReport(ctx, t, work)
		}
	}
	// Progress reports stay quiet. Their persisted evidence accompanies the next
	// real supervision event, even after restart or a report of a different kind.
	for i, c := range v.Criteria {
		if c.At != nil {
			e.Evidence = append(e.Evidence, fmt.Sprintf("criterion %d [%s] %s — %s (%s at %s)",
				i+1, c.State, c.Criterion, c.Evidence, c.By, c.At.UTC().Format(time.RFC3339)))
		}
	}
	if g.Kind == sigOrphaned {
		e.Orphan = g.Orphan
	}
	if g.Kind == sigNoProgress {
		e.Calls, e.Waits = g.Calls, g.Waits
	}
	if g.Kind == sigRecheck || g.Kind == sigOwnerCannot {
		e.Decision = g.Decision
	}
	if g.Kind == sigParkedDue || g.Kind == sigParkedSummary {
		e.Detail, e.Parked = "", s.parkedEntry(ctx, v.Parking())
	}
	if g.Kind == sigParkedDue && e.Parked != nil {
		p := v.Parking()
		e.Parked.Resent, _ = parkedDueReminder(p, g.Key)
		if w := p.AgentWait; w != nil && w.Fallback && w.Outcome == agentWaitOutcomeTimeout && w.LastError != "" {
			e.Detail = agentWaitFallbackPrefix + w.LastError
		}
	}
	if g.Kind == sigParkDecided && st == todobook.ReviewParked { // parked again before this went: what it waits for now
		e.Parked = s.parkedEntry(ctx, v.Parking())
	}
	if g.Kind == sigParkedDue || g.Kind == sigParkDecided {
		// What was decided on the task meanwhile: the answer it waited for may be there (#8044).
		e.Decisions = s.todoDecisionsContext(ctx, t.ID)
	}
	if g.Kind == sigOwnerCannot { // the owner's answer is the signal, not a reason in brackets
		e.Detail, e.Response = "", g.Detail
	}
	if g.Kind == sigCheck {
		e.Report = g.Report
		if g.Report == checkDecidedReport { // the owner's option, the decision as asked, whether the Agent has it
			e.Detail, e.Response, e.Decision, e.Told = "", g.Detail, g.Decision, g.Told
		}
	}
	if g.Kind == sigFailed {
		s.remedyEntry(ctx, t, &e) // its kept tab, and the turn that hears of it (start_remedy.go)
	}
	if g.Kind == sigInbox {
		in := *g.Inbox
		e.Inbox = &in
	}
	if g.Kind == sigAllStopped || len(g.Unlinked) > 0 {
		// An unlinked terminal has no verified reply: its listed preview can be from an earlier binding.
		return e, true, false
	}
	if g.Kind == sigInbox && g.Inbox.ToAgent == "unhandled" {
		// This failure belongs to the delivered turn, not a successor's current reply.
		e.AgentID, e.Session, e.Machine = g.Session, short(g.Session), g.Machine
		if m, ok := s.device(ctx, g.Machine); ok {
			e.Machine = m.Name
		}
		return e, true, false
	}
	g.Machine, g.Session, e.TurnWork = s.noticeTurnSource(ctx, g)
	e.TurnMachine = s.canonical(g.Machine)
	// Where its agent is and what it said last: the whole last answer when it stopped, a line while it works.
	last := supervisequeue.SessionForNotice(s.taskAgents(ctx, t), g.Machine, g.Session, s.canonical, (!isTurnScopedIdle(g) || g.Handoff) && g.Kind != sigReport)
	e.AgentID = cmp.Or(last.SessionID, g.Session)
	e.Session, e.Machine = short(e.AgentID), cmp.Or(last.MachineID, g.Machine)
	if e.Machine != "" && e.AgentID != "" {
		m, _ := s.device(ctx, e.Machine)
		e.Machine = cmp.Or(m.Name, e.Machine)
	}
	if last.SessionID != "" {
		e.LastAt = last.UpdatedAt
		text := strings.TrimSpace(last.LastText)
		if g.Kind == sigReport {
			text = "" // it said what it had to in the report
		} else if g.Kind == supervisequeue.SigReview || g.Kind == sigIdle || g.Kind == supervisequeue.SigUnjudged || g.Kind == sigOutageRecovery {
			if answer := s.lastTurnAnswer(ctx, last.MachineID, last.SessionID); answer != "" {
				text = answer
				e.LastFromTurn = true
			}
		}
		// The files it handed over, copied to this conversation's computer (task_files.go, #10511); the receipt path
		// usually did it already, and a copy here only fills in after a restart.
		s.deliverTaskFiles(ctx, t, last.MachineID, s.conversationMachine(ctx, s.taskReceiver(ctx, t), ""), text)
		e.Files = taskFilePrompts(s.taskFilesNow(t.ID))
		if c, arts, ok := closeout.Parse(text); ok {
			e.Closeout = &prompts.SuperviseCloseout{Status: string(c.Status), Waiting: c.Waiting, Merged: c.Merged, Deployed: c.Deployed,
				Did: c.Did, Verified: c.Verified, Missing: c.Missing}
			if s.checkCloseout(ctx, &c, arts); c.Checked != nil {
				e.Closeout.CheckedMerged, e.Closeout.CheckedDeployed = c.Checked.Merged, c.Checked.Deployed
				e.Closeout.LocalDeployment = c.Checked.LocalDeployment
			}
			for _, a := range arts {
				e.Closeout.Artifacts = append(e.Closeout.Artifacts, string(a.Kind)+" "+a.Ref)
			}
			text = closeout.Strip(text) // told above, in a form that cannot be cut in the middle
		}
		e.Last = clipMiddle(text, 600)
	}
	advice := s.compactionCycles.CheckpointHandoffAdvice(last.MachineID, last.SessionID)
	detailBudget := agentdelivery.DefaultDiagnosticExcerptBytes
	if advice != "" && detailBudget > len(advice)+128 {
		detailBudget -= len(advice) + 1
	}
	e.Detail = agentdelivery.BoundDiagnosticExcerpt(e.Detail, "", "supervision detail", detailBudget)
	if advice != "" {
		e.Detail = agentdelivery.AppendCheckpointHandoffAdvice(e.Detail, &s.compactionCycles, last.MachineID, last.SessionID)
	}
	return e, true, false
}

func (s *Service) agentSendRepliesDigestEntry(ctx context.Context, g superviseSignal, web string, triedQueued bool) (prompts.SuperviseEntry, bool, bool) {
	g, ok := s.agentSendReplyStillValid(g, triedQueued)
	if !ok {
		return prompts.SuperviseEntry{}, false, false
	}
	e := prompts.SuperviseEntry{Title: "Agent follow-up replies", Kind: sigAgentSendReplies, Detail: g.Detail, AgentSendIncomplete: g.AgentSendIncomplete}
	if g.Todo == "" {
		return e, true, false
	}
	t, ok := s.todoNow(g.Todo)
	if !ok || t.DoneAt != nil {
		return prompts.SuperviseEntry{}, false, false
	}
	e.ID, e.Title, e.Link, e.Quiet = t.ID, t.Title, todoLink(web, t.ID), t.Quiet
	s.setEntryTaskContext(ctx, t, web, &e)
	return e, true, false
}

func sortEntries(list []prompts.SuperviseEntry) []prompts.SuperviseEntry {
	return supervisequeue.SortEntries(list)
}

// originDisplayName returns the human-readable title of conversation id (live session title, direction name, saved
// title, or short id fallback).
func (s *Service) originDisplayName(ctx context.Context, cfg Settings, id string) string {
	if id == "" {
		return ""
	}
	machine := s.directionMachine(ctx, cfg, id)
	c, ok := s.session(ctx, machine, id)
	if ok {
		if title := strings.TrimSpace(c.Title); title != "" {
			return title
		}
	}
	if d := s.directions().Of(id); d != nil {
		if name := strings.TrimSpace(d.Name); name != "" {
			return name
		}
	}
	if titles, ok := s.titles.Snapshot(); ok {
		if title := strings.TrimSpace(titles[id].Title()); title != "" {
			return title
		}
	}
	if ok {
		if name := strings.TrimSpace(conversationName(c, cfg.Main)); name != "" {
			return name
		}
	}
	return short(id)
}

// originAttribution returns the origin conversation's id, title, and link for a task dispatched from a non-main
// conversation. Main-chat tasks and task-leader agent refs return empty strings.
func (s *Service) originAttribution(ctx context.Context, t Todo, web string) (id, title, link string) {
	cfg := s.settings(ctx)
	if t.Origin == "" || t.Origin == cfg.Main || s.isLeaderRef(t.Origin) {
		return "", "", ""
	}
	return t.Origin, s.originDisplayName(ctx, cfg, t.Origin), sessionLink(web, s.directionMachine(ctx, cfg, t.Origin), t.Origin, true)
}

// setEntryTaskContext sets the audience and origin of a task entry.
func (s *Service) setEntryTaskContext(ctx context.Context, t Todo, web string, e *prompts.SuperviseEntry) {
	e.Audience = t.Audience
	e.OriginID, e.OriginTitle, e.OriginLink = s.originAttribution(ctx, t, web)
}

// ---- the main conversation's pushes ----

// shouldHoldSupervisionPushes reports whether a supervision or internal card-review relay holds the turn's finish push.
// All supervision rounds across main, direction leads, space supervisors, background supervisor, and ordinary
// conversations stay quietly folded unless the supervisor raises a decision card, failure, or notify_user.
func (s *Service) shouldHoldSupervisionPushes(ctx context.Context, to string, msg relayMsg) bool {
	return msg.standalonePermission() || msg.Tool == superviseTool
}

// holdPushesParam marks an assistant.send whose supervision turn holds the conversation's pushes (holdPushes).
// A competing send releases conversation-wide suppression (call); scheduled inputs carry their own push mode.
const holdPushesParam = "hold_pushes"

// Caller holds dedupMu. Select and settle each key from the same snapshot,
// including on a leader retry after an explicit refusal.
func (s *Service) selectDigestEntries(ctx context.Context, list []superviseSignal, web string, now, prev time.Time, leader bool) (entries []prompts.SuperviseEntry, kept, moot []superviseSignal) {
	entries, kept, moot, retry := supervisequeue.SelectEntries(list, func(g superviseSignal) (prompts.SuperviseEntry, bool, bool) {
		return s.digestEntryChecked(ctx, g, web)
	}, func(g superviseSignal, e prompts.SuperviseEntry) (superviseSignal, bool) {
		g.RenderedDetail = supervisequeue.ReceiptDetail(e)
		if leader {
			if isStop(g) {
				if task, ok := s.todoNow(g.Todo); ok && task.Supervision != nil {
					g.To = task.Supervision.Supervisor
					g.Recipient = task.Supervision.SupervisorSource + ":" + g.To
				}
			}
			key, hash := digestFingerprint(e, g)
			if _, resuming := s.supervise.resuming[[2]string{key, hash}]; resuming {
				return g, false // the first offline resume still owns this acknowledgement
			}
		} else if g.Kind == sigAsk {
			g.Cards = e.Asks
		}
		return g, true
	})
	if len(retry) > 0 {
		at := now
		if len(entries) > 0 {
			at = time.Time{}
		}
		s.restoreDigest(retry, at, prev)
	}
	moot = s.settleStaleStops(moot)
	s.clearSentTodoReady(moot)
	s.clearSentPRMerged(moot)
	s.clearSentParentCloseout(moot)
	s.turnsOutdated(ctx, moot) // what no longer holds is not told after a restart either
	return entries, kept, moot
}
