package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"iter"
	"maps"
	"slices"
	"strings"
	"time"
)

func encodeDigestSignals(list []superviseSignal) string { return supervisequeue.EncodeSignals(list) }

func decodeDigestSignals(raw string) ([]superviseSignal, bool) {
	return supervisequeue.DecodeSignals[superviseSignal](raw)
}

type queuedMsg struct {
	relayMsg
	to string
}

// queuedSupervision yields the supervision messages in queues with their signals, also ones on their way.
func queuedSupervision(queues map[string][]relayMsg) iter.Seq2[queuedMsg, []superviseSignal] {
	return func(yield func(queuedMsg, []superviseSignal) bool) {
		for to, queue := range queues {
			for _, msg := range queue {
				if signals, _ := decodeDigestSignals(msg.Signals); msg.Tool == superviseTool && !yield(queuedMsg{msg, to}, signals) {
					return
				}
			}
		}
	}
}

// queuedConversations is the conversations a message waits for.
func (s *Service) queuedConversations(ctx context.Context) (to []string) {
	s.superviseOutbox().Read(ctx, func(queues map[string][]relayMsg, _ map[string]superviseSignal) {
		to = slices.Collect(maps.Keys(queues))
	})
	return to
}

// Outside directions never appear in a session listing to drain a digest queued by an older manager.
func (s *Service) recoverOutsideDirectionDigests(ctx context.Context) {
	here := s.settings(ctx)
	if here.Main == "" {
		return
	}
	moved := false
	for _, from := range s.queuedConversations(ctx) {
		d, _, _ := s.directions().Snapshot(ctx, from)
		if d.Outside != nil && from != here.Main && s.moveOutsideDirectionDigests(ctx, from, here.Main) {
			moved = true
		}
	}
	if moved {
		s.drainConversations(here.MachineID, []string{here.Main})
	}
}

// Move the queued messages in one checkpoint. Queue admission already acknowledged their fingerprints.
func (s *Service) moveOutsideDirectionDigests(ctx context.Context, from, main string) bool {
	moved, err := s.superviseOutbox().Move(ctx, from, main, func(msg relayMsg) (relayMsg, bool) {
		msg.OnceID = "" // the delivery id includes its destination
		return msg, supervisequeue.Tells(superviseMail{}, msg)
	})
	if err != nil {
		s.logf("supervise: could not move the outside direction's queue to main: %v", err)
	}
	return moved
}

// Keep the same rendering for initial dispatch and a queue that has waited while tasks changed.
func (s *Service) renderQueuedDigest(ctx context.Context, to string, list []prompts.SuperviseEntry, originalFresh ...bool) string {
	here := s.settings(ctx)
	background := to != here.Main && to == here.BackgroundSupervisor
	leader := background || s.supervisionRoleOf(ctx, to).IsLeader()
	fresh := background && !backgroundKeepsContext(here)
	if len(originalFresh) > 0 {
		fresh = originalFresh[0]
	}
	level := supervisionTriage
	if len(list) > 0 && !slices.ContainsFunc(list, func(e prompts.SuperviseEntry) bool { return e.Kind != sigParkedSummary }) {
		level = supervisionInfo
	}
	list = sortEntries(coalesceAgentSendReplyEntries(joinTurnReports(list)))
	return supervisequeue.RenderSuperviseDigest(level, list, leader, background, here.promptContextDedupOn(), fresh, to != here.Main && !leader, escalatedIn(list), askedIn(list), s.quietModeOn(ctx), int(askHoldFor.Minutes()), sigEscalated, sigLeaderStuck, sigOverdue, sigParkedDue, sigParkDecided, sigRecheck, sigUndecidable, sigOwnerCannot, sigCardlessWait, sigInbox)
}

// joinTurnReports delegates to supervisequeue.JoinTurnReports.
func joinTurnReports(list []prompts.SuperviseEntry) []prompts.SuperviseEntry {
	return supervisequeue.JoinTurnReports(list)
}
func superviseSignalMeta(g superviseSignal) supervisequeue.SignalMeta {
	return supervisequeue.DescribeSignal(g.Todo, g.id(), g.Kind, g.Report, g.Handoff, g.At)
}
func relayMsgQueueMeta(m relayMsg) supervisequeue.QueueItemMeta {
	return supervisequeue.DescribeQueueItem(m.QueuedAt, m.At, m.Depth, m.Urgent, m.DecisionAt)
}
func eligibleBacklogSupervision(m relayMsg, inDoubt bool) ([]superviseSignal, bool) {
	if m.Tool != superviseTool || m.Withdrawn || m.DecisionImageRefs != "" || !m.TriedAt.IsZero() || !m.DoubtedAt.IsZero() || m.Looks != 0 || !m.LookAfter.IsZero() || m.DeliveryQueued || m.TodoDeliveryID != "" || !m.Due.IsZero() || inDoubt {
		return nil, false
	}
	signals, structured := decodeDigestSignals(m.Signals)
	if !structured || len(signals) == 0 || slices.ContainsFunc(signals, func(g superviseSignal) bool { return hasTodoDelivery(g) || g.TaskResultID != "" }) {
		return nil, false
	}
	return signals, true
}

// recheckDigestTo honors explicit moves through the same policy as immediate dispatch. Otherwise it preserves
func (s *Service) recheckDigestTo(ctx context.Context, cfg Settings, g superviseSignal) string {
	t, ok := s.todoNow(g.Todo)
	if g.TaskResultID != "" {
		return g.To
	}
	if g.To != "" || t.Supervision.assigned() || s.independentFollowup(cfg, g) {
		return s.digestTo(ctx, cfg, g)
	}
	if !ok || t.Supervision == nil || t.Supervision.Supervisor == "" || t.Supervision.Supervisor == cfg.Main || t.Supervision.state(t) == reviewNeedsUser && g.Kind != sigAllStopped {
		return cfg.Main
	}
	switch g.Kind {
	case sigEscalated, sigFailed, sigStarted, sigLeaderStuck, sigLeaderDown, sigStuckEscalated, sigDirectionIdle:
		return cfg.Main
	}
	return t.Supervision.Supervisor
}

// recheckDigestTarget resolves the delivery conversation for the supervisor preserved by recheckDigestTo.
func (s *Service) recheckDigestTarget(ctx context.Context, cfg Settings, g superviseSignal) string {
	return s.digestConversation(ctx, cfg, g, s.recheckDigestTo(ctx, cfg, g))
}

// queuedDigestTarget is the conversation signal g of msg, queued for conversation to, belongs in now. An Outbox-owned
func (s *Service) queuedDigestTarget(ctx context.Context, cfg Settings, to string, msg relayMsg, g superviseSignal) string {
	if g.Kind == sigAllStopped {
		g.To = s.stopRoute(cfg, g)
		return s.routeTo(ctx, cfg, g, func(id string) bool { return s.backgroundThere(ctx, cfg, id) })
	}
	target := s.recheckDigestTarget(ctx, cfg, g)
	if msg.TodoDeliveryID != "" && target != "" && target != to && s.digestTarget(ctx, cfg, g) == to {
		return to
	}
	return target
}

// Recheck structured queue entries at the last delivery boundary. Unknown task state keeps the original queue.
func (s *Service) recheckQueuedDigest(ctx context.Context, to string, msg relayMsg) (relayMsg, bool, bool) {
	next, stale, keep, _ := s.recheckQueuedDigestDetailed(ctx, to, msg)
	return next, stale, keep
}

// recheckQueuedDigestDetailed is recheckQueuedDigest, additionally reporting triedMismatch when a tried/doubted
func (s *Service) recheckQueuedDigestDetailed(ctx context.Context, to string, msg relayMsg) (relayMsg, bool, bool, bool) {
	merged := false
	next, stale, keep, mismatch := s.recheckQueuedDigestAtDetailed(ctx, to, msg, false, nil, &merged)
	if keep && merged {
		// An absorbed sibling can require a retry even when the selected head is ready.
		return s.recheckQueuedDigestAtDetailed(ctx, to, msg, false, nil, nil)
	}
	return next, stale, keep, mismatch
}

// recheckQueuedDigestAt is recheckQueuedDigest, optionally for a queued message behind the head. The timeout sweep
func (s *Service) recheckQueuedDigestAt(ctx context.Context, to string, msg relayMsg, anywhere bool, change func(superviseSignal) (superviseSignal, bool)) (relayMsg, bool, bool) {
	next, stale, keep, _ := s.recheckQueuedDigestAtDetailed(ctx, to, msg, anywhere, change, nil)
	return next, stale, keep
}
func (s *Service) legacySupervisionAllStaleFor(ctx context.Context, cfg Settings, to, text string) bool {
	ids := supervisequeue.LegacyTodoIDs(legacySuperviseEntryIDRe.FindAllStringSubmatch(text, -1))
	if len(ids) == 0 {
		return false
	}
	for _, id := range ids {
		t, ok := s.todoNow(id)
		if !ok || t.closedForGood() || (t.Supervision != nil && t.Supervision.assigned() && s.effectiveSupervisor(ctx, cfg, t) != to) {
			continue
		}
		return false
	}
	return true
}
func (s *Service) dropAnywhereSupervision(ctx context.Context, to string, msg relayMsg) bool {
	return s.superviseOutbox().Revise(ctx, to, false, &digestRevision{s: s, to: to, msg: msg, anywhere: true})
}

// digestRevision is queued supervision message msg as its signals stand now (relay.Revision): next stays for to, moved
// goes to the supervisors its other signals have now, and deferred waits in the outbox.
type digestRevision struct {
	s                   *Service
	to                  string
	msg                 relayMsg
	next                *relayMsg // nil: nothing of it stays
	absorbed            []relayMsg
	anywhere, untouched bool // msg need not be the first; it may only be split while nobody tried it
	rewords             bool // it was tried, and next is not what was sent
	moved               map[string]relayMsg
	signals             map[string][]superviseSignal
	deferred            []superviseSignal
	frozen              bool // that is why nothing was changed
}

func (r *digestRevision) Find(queue []relayMsg) (rest []relayMsg, at int, ok bool) {
	rest, at, ok = supervisequeue.Locate(queue, r.msg, r.absorbed, r.anywhere, sameRelayValue)
	if ok && len(r.deferred) > 0 && r.s.relays.tries.InDoubt(relayMsgID(r.to, r.msg)) {
		return rest, at, false
	}
	if ok && r.untouched {
		_, ok = eligibleBacklogSupervision(r.msg, r.s.relays.tries.InDoubt(relayMsgID(r.to, r.msg)))
	}
	r.frozen = ok && r.rewords // a tried send keeps its identity while signals still belong to to
	return rest, at, ok && !r.frozen
}

func (r *digestRevision) Left() (relayMsg, bool) {
	if r.next == nil {
		return relayMsg{}, false
	}
	return *r.next, true
}

func (r *digestRevision) Moved(queues map[string][]relayMsg, pending map[string]superviseSignal) (_ map[string]relayMsg, ok bool) {
	r.moved, ok = supervisequeue.Undelivered(r.moved, r.signals, func(to string, g superviseSignal) bool {
		return r.s.relays.deliveredSupervise.Has(to, supervisequeue.SignalKey(g.id(), g.Key)) || supervisionQueueHasSignal(queues[to], pending, nil, to, g)
	})
	return r.moved, ok
}

// Enter leaves every deferred signal in the durable outbox: a crash after the rewrite must not lose it.
func (r *digestRevision) Enter(pending map[string]superviseSignal) bool {
	next, deferred := supervisequeue.WithDeferred(pending, r.deferred, superviseSignal.id, superviseSignal.over)
	maps.Copy(pending, next)
	r.deferred = deferred
	return len(deferred) > 0
}

func digestSignalKeys(raw string) []string {
	return supervisequeue.SignalKeys(raw, func(g superviseSignal) string { return supervisequeue.SignalKey(g.id(), g.Key) })
}

func supervisionQueueHasSignal(q []relayMsg, pending, live map[string]superviseSignal, target string, g superviseSignal) bool {
	return supervisequeue.QueueHasSignal(q, pending, live, target, g.id(), g.Key,
		func(s superviseSignal) string { return s.Key },
		func(s superviseSignal, dst string) bool { return s.To == dst || s.Recipient == dst },
		func(m relayMsg) ([]superviseSignal, bool) {
			if m.Tool != superviseTool || m.Withdrawn {
				return nil, false
			}
			return decodeDigestSignals(m.Signals)
		},
		func(s superviseSignal) string { return s.id() },
	)
}
func (s *Service) supervisionAlreadyToldTarget(ctx context.Context, from, target string, e prompts.SuperviseEntry, g superviseSignal, msgAt time.Time) bool {
	s.supervise.dedupMu.Lock()
	defer s.supervise.dedupMu.Unlock()
	return s.toldTargetLocked(ctx, from, target, e, g, msgAt)
}

func (s *Service) toldTargetLocked(ctx context.Context, from, target string, e prompts.SuperviseEntry, g superviseSignal, msgAt time.Time) bool {
	g.To = target
	keyTarget, hashTarget := digestFingerprint(e, g)
	alt := g
	alt.To = from
	if alt.Recipient != "" {
		alt.Recipient = from
	}
	source, _ := digestFingerprint(e, alt)
	var review, reviewHash, epoch string
	if g.Kind == sigReview {
		g.Recipient = target
		review, reviewHash = digestFingerprint(e, g)
	}
	if isStop(g) {
		epoch = supervisequeue.AssignmentSlot(g.Todo)
	}
	return supervisequeue.ToldTarget(ctx, s.store(), superviseDedupKey, s.supervise.dedup, keyTarget, hashTarget, source, review, reviewHash, epoch, msgAt, readFingerprint)
}

func (s *Service) recheckQueuedDigestAtDetailed(ctx context.Context, to string, msg relayMsg, anywhere bool, change func(superviseSignal) (superviseSignal, bool), merged *bool) (relayMsg, bool, bool, bool) {
	if msg.ReviewRefusal != "" {
		return msg, false, true, false // only the ledger write can retire this receipt
	}
	if msg.Signals == "" {
		if legacySuperviseEntryIDRe.MatchString(msg.Text) {
			if err := s.ensureTodosLoaded(ctx); err != nil {
				return msg, false, true, false
			}
			if s.legacySupervisionAllStaleFor(ctx, s.settings(ctx), to, msg.Text) {
				if anywhere {
					if !s.dropAnywhereSupervision(ctx, to, msg) {
						return msg, false, true, false
					}
					s.publish(ctx)
				}
				return msg, true, false, false
			}
		}
		return msg, false, false, false
	}
	signals, valid := decodeDigestSignals(msg.Signals)
	if !valid || len(signals) == 0 {
		return msg, false, true, false
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return msg, false, true, false
	}
	now := time.Now()
	tried := !msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero()
	var absorbed []relayMsg
	var backlogMeta supervisequeue.BacklogMeta
	var compactStats supervisequeue.Stats
	if merged != nil && !tried {
		s.superviseOutbox().Read(ctx, func(queues map[string][]relayMsg, _ map[string]superviseSignal) {
			if q := queues[to]; len(q) > 0 && sameRelayValue(q[0], msg) {
				if compacted, abs, meta, stats := supervisequeue.CollectBacklog(q, func(m relayMsg) ([]superviseSignal, bool) {
					return eligibleBacklogSupervision(m, s.relays.tries.InDoubt(relayMsgID(to, m)))
				}, relayMsgQueueMeta, superviseSignalMeta, mergeTwoSignals); len(compacted) > 0 {
					signals, absorbed, backlogMeta, compactStats = compacted, abs, meta, stats
					*merged = len(absorbed) > 0
				}
			}
		})
	}
	var deferred, withdrawn []superviseSignal
	if !tried {
		before := len(signals)
		signals = slices.DeleteFunc(signals, func(g superviseSignal) bool { return s.routineSignalSuppressed(g, now) })
		if dropped := before - len(signals); dropped > 0 {
			s.logf("supervise: %d queued routine signal(s) suppressed by task state or recent owner input", dropped)
		}
		signals, deferred = s.partitionFinalWakeSignals(ctx, signals, now, "drain")
	}
	// A tried message cannot change its text or identity; do not let wake partitioning strand it at the queue head.
	ctx, signals, unresolved := s.allStoppedBatch(ctx, signals)
	here, web := s.settings(ctx), s.webBase(ctx)
	groups := map[string][]superviseSignal{}
	entries := map[string][]prompts.SuperviseEntry{}
	for i, g := range signals {
		signals[i] = s.currentSupervisorSignal(g)
		signals[i].queuedCopy = true
	}
	if !tried {
		signals, _ = supervisequeue.CompactSignals(signals, superviseSignalMeta, mergeTwoSignals)
	} else {
		signals = mergeSignals(nil, signals)
	}
	for _, g := range signals {
		if s.externalRunFollowUpPaused(ctx, g) {
			continue // the outbox still owns the follow-up
		}
		if g.TaskResultID != "" || g.ordinaryTaskReview() {
			if current, err := s.taskResultSignalCurrent(ctx, g); err != nil {
				return msg, false, true, false
			} else if !current {
				continue
			}
		}
		if live, err := s.todoSignalLive(ctx, g); err != nil {
			return msg, false, true, false
		} else if !live {
			continue
		}
		if t, ok := s.todoNow(g.Todo); ok && t.DoneAt == nil && g.Kind == sigNeedsYou {
			if _, known := s.taskNeedsRecheck(ctx, t); !known {
				return msg, false, true, false
			}
		}
		if g.Kind == sigTodoReady {
			if t, ok := s.todoNow(g.Todo); ok && t.DoneAt == nil {
				if _, _, err := s.checkTodoAfterReady(ctx, t); err != nil {
					return msg, false, true, false
				}
			}
		}
		if g.Kind == sigPRMerged {
			if t, ok := s.todoNow(g.Todo); ok && t.DoneAt == nil {
				if _, _, err := s.checkUnparkedPRMerged(ctx, t, g.PRURL); err != nil {
					return msg, false, true, false
				}
			}
		}
		if g.Kind == sigParentCloseout {
			if t, ok := s.todoNow(g.Todo); ok && t.DoneAt == nil {
				if _, _, _, err := s.checkParentCloseoutReady(ctx, t); err != nil {
					return msg, false, true, false
				}
			}
		}
		if g.Kind == sigCoveredByDone {
			// The look-back is valid as long as the covering task is terminal; the digest entry revalidates exact state.
			if g.CoveredByDone != nil && g.CoveredByDone.HealthReason == "" {
				if target, ok := s.todoNow(g.CoveredByDone.TargetID); ok {
					if !(target.DoneAt != nil || target.Cancelled() || target.StartError != "") {
						continue
					}
				}
			}
		}
		var e prompts.SuperviseEntry
		var ok, retry bool
		if g.Kind == sigAdmissionWait || g.matterWake() || g.BgJob != nil || g.todoV2Wake() {
			e, ok, retry = s.digestEntryForCurrentSignal(ctx, g, web)
		} else {
			if g.Kind == sigCardlessWait && s.cardlessDigestShouldRetry(g) {
				return msg, false, true, false
			}
			if !tried && g.DriftCheck != "" {
				if t, ok := s.todoNow(g.Todo); !ok || !s.driftCheckStillValid(ctx, to, t, prompts.SuperviseEntry{}, g) {
					clearSignalDriftCheck(&g)
				}
			}
			e, ok, retry = s.digestEntryRecheck(ctx, g, web, tried) // retry: an Inbox item or wake whose task's PR roles are unread now
			retry = retry || !ok && g.Kind == sigAsk && s.fleet.cards.WakeInFlight(g.Todo, g.To)
		}
		if retry {
			return msg, false, true, false
		} else if !ok && !tried && g.Kind == sigAllStopped {
			withdrawn = append(withdrawn, g)
		} else if ok {
			if g.Kind == sigAsk {
				g.Cards = e.Asks
			}
			// A worker reassigned to an Agent needs the ordinary dispatcher, not assistant.send to its old conversation.
			if _, handled, _ := s.leaderRoute(g); handled {
				return msg, false, true, false
			}
			if change != nil {
				if changed, replace := change(g); replace {
					g = changed
					if e, ok, retry = s.digestEntryRecheck(ctx, g, web, tried); retry {
						return msg, false, true, false
					} else if !ok {
						continue
					}
				}
			}
			// Unsent legacy Main notices need the same cold start and grant as a fresh digest.
			if !tried && !msg.DeliveryQueued && to == here.Main && s.independentFollowup(here, g) {
				deferred = append(deferred, g)
				continue
			}
			target := s.queuedDigestTarget(ctx, here, to, msg, g)
			if target == "" {
				unresolved = append(unresolved, g)
				continue
			}
			if !tried && (e.DriftCheck != "" || g.DriftCheck != "") {
				if t, ok := s.todoNow(g.Todo); !ok || !s.driftCheckStillValid(ctx, target, t, e, g) {
					e.DriftCheck = ""
					clearSignalDriftCheck(&g)
				}
			}
			groups[target] = append(groups[target], g)
			entries[target] = append(entries[target], e)
		}
	}
	// Retry an absorbed sibling separately. Only split a single untried head with work ready here.
	if tried && len(unresolved) > 0 && len(groups[to]) > 0 {
		return msg, false, true, true
	}
	if len(unresolved) > 0 && (anywhere || len(absorbed) > 0 || len(groups[to]) == 0) {
		return msg, false, true, false
	}
	for _, g := range unresolved {
		g.hold = g.hold.Defer(now, time.Time{}, "")
		deferred = append(deferred, g)
	}
	if len(groups) == 0 && len(deferred) == 0 && len(withdrawn) == 0 {
		if anywhere {
			if !s.dropAnywhereSupervision(ctx, to, msg) {
				return msg, false, true, false
			}
			s.publish(ctx)
			return msg, true, false, false
		}
		if len(absorbed) > 0 {
			if !s.superviseOutbox().Revise(ctx, to, true, &digestRevision{s: s, to: to, msg: msg, next: &msg, absorbed: absorbed}) {
				return msg, false, true, false
			}
			s.logf("supervise: pruned %d stale queued digest(s) for %s (%d duplicate, %d superseded)", len(absorbed)+1, short(to), compactStats.FoldedDuplicates(), compactStats.PrunedSuperseded())
		}
		return msg, true, false, false
	}
	next := msg
	next.OnceID = relayMsgID(to, msg)
	next.Signals = encodeDigestSignals(groups[to])
	next.DecisionImageRefs = taskapp.EncodeSignalImageRefs(groups[to], func(g superviseSignal) (string, string) { return g.Todo, g.DecisionImageAskKey })
	if len(groups[to]) > 0 {
		next.Text = s.renderQueuedDigest(ctx, to, entries[to], prompts.IsSuperviseRound(msg.Text))
		next.Urgent = anyDecision(groups[to])
	}
	if len(absorbed) > 0 {
		supervisequeue.ApplyBacklog((*relayMessage)(&next), backlogMeta, msg.Urgent, now)
	}
	// Render before taking the queue lock: rendering may read other service state.
	moved := map[string]relayMsg{}
	movedSignals := map[string][]superviseSignal{}
	for target, list := range groups {
		if target == to {
			continue
		}
		var targetQueue []relayMsg
		var pendingSnap map[string]superviseSignal
		var deliveredSnap map[string]time.Time
		s.superviseOutbox().Read(ctx, func(queues map[string][]relayMsg, pending map[string]superviseSignal) {
			targetQueue, pendingSnap, deliveredSnap = slices.Clone(queues[target]), maps.Clone(pending), s.relays.deliveredSupervise.Snapshot(target)
		})
		s.supervise.mu.Lock()
		livePending := maps.Clone(s.supervise.pending)
		s.supervise.mu.Unlock()
		var filtered []superviseSignal
		var filteredEntries []prompts.SuperviseEntry
		for i, g := range list {
			gm := g
			gm.To = target
			if gm.Kind == sigAllStopped {
				gm.hold = gm.hold.RememberRoute(target, here.BackgroundSupervisor)
			}
			if gm.Recipient != "" && gm.Recipient != target && (gm.Kind == sigReview ||
				gm.Kind == sigFailed && target == here.BackgroundSupervisor && s.independentFollowup(here, g)) {
				gm.Recipient = target
			}
			if _, already := deliveredSnap[supervisequeue.SignalKey(gm.id(), gm.Key)]; already ||
				supervisionQueueHasSignal(targetQueue, pendingSnap, livePending, target, gm) ||
				s.supervisionAlreadyToldTarget(ctx, to, target, entries[target][i], gm, msg.At) {
				continue
			}
			filtered = append(filtered, gm)
			filteredEntries = append(filteredEntries, entries[target][i])
		}
		if len(filtered) == 0 {
			continue // the target already owns these signals, so no new send is needed
		}
		if tried {
			// The original receipt can still arrive. Keep its address and identity.
			return msg, false, true, true
		}
		m := msg
		m.OnceID, m.Withdrawn = "", false
		m.clearAttemptState()
		m.Text = s.renderQueuedDigest(ctx, target, filteredEntries)
		m.Signals, m.Urgent = encodeDigestSignals(filtered), anyDecision(filtered)
		m.DecisionImageRefs = taskapp.EncodeSignalImageRefs(filtered, func(g superviseSignal) (string, string) { return g.Todo, g.DecisionImageAskKey })
		moved[target], movedSignals[target] = m, filtered
	}
	rev := &digestRevision{s: s, to: to, msg: msg, absorbed: absorbed, anywhere: anywhere, untouched: len(unresolved) > 0 || len(withdrawn) > 0, moved: moved, signals: movedSignals, deferred: deferred}
	if len(groups[to]) > 0 {
		rev.next, rev.rewords = &next, tried && (next.Text != msg.Text || len(groups) > 1)
	}
	// Moves, the rewritten source and the deferred signals are saved together, before anything can send the new payload.
	outbox := s.settlingOutbox(func(book map[string]bool) {
		recordStops(book, supervisequeue.ReleaseStop, withdrawn, to, msg, "")
		recordStops(book, supervisequeue.DeferredStop, rev.deferred, to, msg, "")
		for dest := range rev.moved {
			recordStops(book, supervisequeue.MoveStop, rev.signals[dest], to, msg, dest)
		}
	})
	if !outbox.Revise(ctx, to, !anywhere, rev) {
		return msg, false, true, rev.frozen
	}
	if compactStats.Changed() {
		s.logf("supervise: compacted %d queued digest(s) for %s (%d duplicate, %d superseded)", compactStats.AbsorbedMessages()+1, short(to), compactStats.FoldedDuplicates(), compactStats.PrunedSuperseded())
	}
	if len(rev.moved) > 0 || (len(groups[to]) == 0 && anywhere) {
		s.publish(ctx)
	}
	if len(withdrawn) > 0 || len(rev.moved) > 0 || len(rev.deferred) > 0 {
		s.reconcileStops(ctx)
	}
	s.restoreDrainedWakeSignals(ctx, slices.DeleteFunc(rev.deferred, isStop), web, now)
	return next, len(groups[to]) == 0, false, false
}
func (s *Service) recheckSupervisionWhere(ctx context.Context, convs []string, match func(relayMsg) bool) {
	var candidates []staleSupervisorRelay
	s.superviseOutbox().Read(ctx, func(queues map[string][]relayMsg, _ map[string]superviseSignal) {
		for to, queue := range queues {
			if convs != nil && !slices.Contains(convs, to) || (relayQueues{s}).Held(to) {
				continue
			}
			for _, m := range queue {
				if m.Tool == superviseTool && !m.Withdrawn && match(m) {
					candidates = append(candidates, staleSupervisorRelay{to: to, msg: m})
				}
			}
		}
	})
	for _, c := range candidates {
		s.recheckQueuedDigestAt(ctx, c.to, c.msg, true, nil)
	}
}
func (s *Service) retireStaleSupervisionForTodo(ctx context.Context, todoID string) {
	if todoID == "" {
		return
	}
	s.recheckSupervisionWhere(ctx, nil, func(m relayMsg) bool {
		inDoubt := !m.TriedAt.IsZero() || !m.DoubtedAt.IsZero() || m.DeliveryQueued
		if sigs, ok := decodeDigestSignals(m.Signals); ok && len(sigs) > 0 {
			hasTodo := slices.ContainsFunc(sigs, func(g superviseSignal) bool { return g.Todo == todoID })
			hasOther := slices.ContainsFunc(sigs, func(g superviseSignal) bool { return g.Todo != todoID })
			return hasTodo && (!inDoubt || !hasOther)
		}
		return m.Signals == "" && !inDoubt && strings.Contains(m.Text, todoID)
	})
}
func (s *Service) recheckSetupBlockedSupervision(ctx context.Context) {
	b := &s.relays
	b.mu.Lock()
	convs := b.setup.Conversations()
	b.mu.Unlock()
	if len(convs) > 0 {
		s.recheckSupervisionWhere(ctx, convs, func(relayMsg) bool { return true })
	}
}

// restoreDrainedWakeSignals runs only after the durable queue rewrite and outbox restoration have committed together.
func (s *Service) restoreDrainedWakeSignals(ctx context.Context, deferred []superviseSignal, web string, now time.Time) {
	if len(deferred) == 0 {
		return
	}
	s.supervise.dedupMu.Lock()
	defer s.supervise.dedupMu.Unlock()
	deferred, err := s.releaseSupervision(ctx, deferred, web)
	if err != nil {
		s.logf("supervise: deferred release: %v", err)
		return
	}
	if len(deferred) == 0 {
		return
	}
	s.turnsUntold(ctx, deferred)
	for i := range deferred {
		deferred[i].queuedCopy, deferred[i].batchTo, deferred[i].batchUntil = false, "", time.Time{}
	}
	s.restoreDigest(deferred, now, time.Time{})
}

// Read the payload that is actually queued, rather than the last in-memory digest (which may have drained).
func (s *Service) queuedDigestSignals(to string) []superviseSignal {
	// A pre-signals relay has no structured payload, so retain the legacy book's fallback without nesting the locks in
	s.supervise.mu.Lock()
	legacy := slices.Clone(s.supervise.queued[to])
	s.supervise.mu.Unlock()
	var waiting []superviseSignal
	s.superviseOutbox().Read(context.Background(), func(queues map[string][]relayMsg, _ map[string]superviseSignal) {
		for i, msg := range queues[to] {
			if msg.Tool != superviseTool || i == 0 && (relayQueues{s}).Sending(to) { // on its way: replaceQueuedSupervise leaves it too
				continue
			}
			if waiting = legacy; msg.Signals != "" {
				waiting, _ = decodeDigestSignals(msg.Signals)
			}
			return
		}
	})
	return waiting
}

// noteToldSignals keeps what supervision message msg told, for raiseRewound: without the words, which may be what the model refused.
func (s *Service) noteToldSignals(ctx context.Context, to string, msg relayMsg, signals []superviseSignal) {
	told := map[string]json.RawMessage{}
	relayID := relayMsgID(to, msg)
	for _, g := range signals {
		if g.Kind == sigFailed && !g.Remedying && s.isBackground(ctx, to) && s.independentFollowup(s.settings(ctx), g) {
			if t, ok := s.todoNow(g.Todo); ok && t.failedStart() && !t.DoneAt.After(g.failedGeneration()) {
				if g.To == to {
					s.rememberLegacyBackground(to, []superviseSignal{g})
				}
				s.supervise.mu.Lock()
				s.supervise.retryReceipts.Record(to, relayID, g.Todo, *t.DoneAt)
				s.supervise.mu.Unlock()
			}
		}
		g.Detail, g.Ask, g.DriftCheck, g.ExternalSource, g.BreakerNote, g.TaskResultID = "", "", "", "", "", ""
		g.Evidence, g.Cards, g.Decision, g.Breaker, g.Deliveries, g.Rewound, g.Untold = nil, nil, nil, nil, nil, time.Time{}, false
		if in := g.Inbox; in != nil {
			g.Inbox = &prompts.SuperviseInbox{Item: in.Item, URL: in.URL, ToAgent: in.ToAgent, AfterAcceptance: in.AfterAcceptance, PRs: in.PRs}
		}
		told[g.own()], _ = json.Marshal(g) // one Agent's does not take the place of another's
	}
	s.logicalHistory().NoteTold(ctx, to, relayID, cmp.Or(msg.TriedAt, msg.At), told)
}

// raiseRewound raises signal raw again: a rewind took out the message that told it. While one of its task and kind waits anywhere, it
// says false and is asked again: by then that one was told, or was held back as told before. So it does while the computer of the Agent
// it names does not answer, as nobody knows then whether it still stands. digestMu is held.
func (s *Service) raiseRewound(ctx context.Context, _ string, raw json.RawMessage, told time.Time) bool {
	var g superviseSignal
	err := json.Unmarshal(raw, &g)
	g.Rewound, g.Untold = told, true
	if _, valid := s.agentSendReplyStillValid(g, false); err != nil || !valid || !s.supervisionAllowed(ctx, g) {
		return true
	}
	if t, _ := s.todoNow(g.Todo); s.agentAway(ctx, t, g) {
		return false
	}
	s.restoreSupervisePending(ctx)
	waits := false
	loaded := s.superviseOutbox().Read(ctx, func(queues map[string][]relayMsg, pending map[string]superviseSignal) {
		_, waits = pending[g.id()]
		for _, signals := range queuedSupervision(queues) {
			waits = waits || slices.ContainsFunc(signals, func(q superviseSignal) bool { return q.id() == g.id() })
		}
	})
	return loaded && !waits && s.signalReplacing(nil, g)
}

// agentAway says the Agent g names is still one of t's, and its computer does not answer. What was listed before it went off is no answer.
func (s *Service) agentAway(ctx context.Context, t Todo, g superviseSignal) bool {
	if !slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.active() && a.SessionID == g.Session }) {
		return false
	}
	list, _, complete, err := s.sessionsMutedWithCompleteness(ctx, g.Machine)
	return !complete && !errors.Is(err, ErrNoDevice) && !slices.ContainsFunc(list, func(c proto.Session) bool {
		return c.SessionID == g.Session && c.Status != proto.StatusUnknown && c.Status != proto.StatusOffline
	})
}

// rewoundEntry is a signal whose message was rewound away, while it stands: the task's title, the signal and the link.
func (s *Service) rewoundEntry(ctx context.Context, g superviseSignal, web string) (prompts.SuperviseEntry, bool, bool) {
	t, _ := s.todoNow(g.Todo)
	agents := s.taskAgents(ctx, t)
	agents = currentTaskAgents(agents, supersededAgents(t, agents))
	if g.Todo == "" { // it is about a direction's own conversation
		if closed, known := (&directionIdleHost{Base: s, s: s}).Closed(ctx, g.RaisedBy); closed || !known {
			return prompts.SuperviseEntry{}, false, !known
		}
		lead, _ := s.session(ctx, cmp.Or(g.Machine, s.directionMachineNow(ctx, g.RaisedBy)), cmp.Or(g.Session, g.RaisedBy))
		agents = []proto.Session{lead}
	}
	agents = supervisequeue.TurnsOnly(agents, roundbind.IsStandaloneCompactionRow)
	by := supervisequeue.SettledBy(g.Kind, g.Kind == sigIdle && g.Handoff || g.Unreachable || strings.HasPrefix(g.Key, nodeRecoveryKeyPrefix),
		g.inboxForwardFailed() || g.Kind == sigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled")
	v := cmp.Or(t.Supervision, &Supervision{})
	reviewed := slices.ContainsFunc(v.Reviews, func(r TaskReview) bool { return r.By == "" && r.At.After(g.Rewound) })
	wrote := v.FollowedUpAt != nil && v.FollowedUpAt.After(g.Rewound)
	if s.agentAway(ctx, t, g) { // it went off since this was raised: no other Agent stands in for it
		agents, wrote = nil, wrote && len(t.Agents) == 1
	}
	if by.Settled(reviewed, wrote, agents, s.canonical(g.Machine), g.Session, g.Rewound) {
		return prompts.SuperviseEntry{}, false, false
	}
	g.Rewound, g.queuedCopy = time.Time{}, true
	e, ok, retry := s.digestEntryRecheck(ctx, g, web, true)
	return e.AfterRewind(), ok, retry
}

// tellRewound leaves sender a quiet notice that its message was rewound away in conversation to.
func (s *Service) tellRewound(ctx context.Context, sender, to, id string, sent time.Time) bool {
	_, kept := s.keepRelayLater(sender, relayMsg{From: to, FromTitle: s.originDisplayName(ctx, s.settings(ctx), to), Tool: cardRelayRefusal, OnceID: "rewound:" + id, At: time.Now().UTC(),
		Text: i18n.T(s.lang(ctx), "assistant-conversations.relay_rewound", i18n.Args{"time": sent.In(s.location(ctx)).Format("01-02 15:04")})})
	_, deleted, _ := s.deletedConversation(ctx, "", sender)
	return kept || deleted
}
