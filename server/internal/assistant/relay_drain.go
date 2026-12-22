package assistant

import (
	"cmp"
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"maps"
	"slices"
	"strings"
	"time"
)

type relayTimings struct{ present, decision, start, maxTurn time.Duration }

// A nil snapshot uses production limits. A zero test duration disables that gate.
func (b *relayBook) timings() relayTimings {
	if v := b.timingOverride.Load(); v != nil {
		return *v
	}
	return defaultRelayTimings()
}

func defaultRelayTimings() relayTimings {
	return relayTimings{present: ownerPresentFor, decision: relayDecisionMax, start: ownerTurnStartWait, maxTurn: ownerTurnMax}
}

var (
	// relayRankMaxWait bounds priority overtaking so new automatic input cannot consume every idle boundary ahead of an older relay.
	relayRankMaxWait = 5 * time.Minute
	// relaySupervisionMax caps how long a non-decision supervision digest (completed reports, reviews) is held for a
	relaySupervisionMax = 10 * time.Minute
	// relayRetryGap is how long a conversation that did not take a message (relayBook.failedAt) waits for the next try.
	relayRetryGap = 30 * time.Second
	// relaySetupBackoffMax caps exponential backoff for setup-class relay failures (e.g. launcher_missing, claude_missing).
	relaySetupBackoffMax = supervisequeue.SetupBackoffMax
	// relayPlaceholderGoneRetries bounds how many "is gone" answers a queued relay tolerates while the receiver is still
	relayPlaceholderGoneRetries = 3
	// relayPermanentMaxRetries bounds consecutive permanent RPC failures (archived thread, missing rollout, -32600)
	relayPermanentMaxRetries = 3
)

const (
	ownerPresentFor    = 2 * time.Minute  // scheduled-run presence window after the owner's last message
	relayDecisionMax   = 5 * time.Minute  // maximum scheduled hold from the due time
	ownerTurnStartWait = time.Minute      // no working session observed after owner input
	ownerTurnMax       = 30 * time.Minute // working without a turn end, refreshed by new input

	relayRankAnswer   = supervisequeue.RankAnswer
	relayRankDecision = supervisequeue.RankDecision
	relayRankOther    = supervisequeue.RankOther
)

func (msg relayMsg) decisionWaiting() bool {
	return supervisequeue.DecisionWaiting(msg.Tool, msg.State, askAnswerTool, superviseTool, noticeTool, msg.Urgent, msg.standalonePermission())
}
func (msg relayMsg) rank() int            { return msg.rankIn(false) }
func (msg relayMsg) rankIn(lead bool) int { return msg.rankInWith(lead, false) }
func (msg relayMsg) rankInWith(lead, urgentRelay bool) int {
	return supervisequeue.RelayRankInWith(msg.Tool, askAnswerTool, noticeTool, msg.Handover, msg.decisionWaiting(), lead, msg.Priority, urgentRelay)
}

// waitsOnDecision: somebody waits on what the conversation decides about the signal, so a present owner holds the
func (g superviseSignal) waitsOnDecision() bool {
	switch g.Kind {
	case sigReview, sigStarted, sigAgentSendReplies:
		return false
	case sigReport:
		return g.Report == upReportQuestion || g.Report == upReportBlocked
	}
	return g.immediate()
}

// anyDecision: one of the signals of a supervision message waits on a decision (relayMsg.Urgent).
func anyDecision(list []superviseSignal) bool {
	return slices.ContainsFunc(list, func(g superviseSignal) bool { return g.waitsOnDecision() })
}
func (msg relayMsg) failedStartWake() bool {
	if msg.Tool != superviseTool || !msg.Urgent {
		return false
	}
	signals, ok := decodeDigestSignals(msg.Signals)
	return ok && slices.ContainsFunc(signals, func(g superviseSignal) bool { return g.Kind == sigFailed })
}

// relayKind is what a queued message counts as in the availability metrics (availability/availability.go): its message
func relayKind(msg relayMsg) string {
	if src := msg.source(); src != nil {
		return src.Kind
	}
	return roundNotice
}

func mainBackgroundHoldApplies(cfg Settings, to string, msg relayMsg) bool {
	return cfg.mainBackgroundHoldsTurn() && to != "" && to == cfg.Main && msg.TodoDeliveryID == "" && (msg.Tool != superviseTool || !supervisequeue.HasDeliveryTrackedSignal(msg.Signals)) && supervisequeue.HoldsMainTurn(msg.Tool, msg.State, msg.Card, msg.Urgent || relaypriority.IsUrgent(msg.Priority, false), msg.Quote != nil || msg.Handover != "", msg.Answers != "", msg.Interject, msg.Owner)
}

// Once the hold applies, a failed keep must never fall through to waking main.
func (s *Service) holdMainBackground(ctx context.Context, to string, msg relayMsg) (bool, error) {
	if !mainBackgroundHoldApplies(s.settings(ctx), to, msg) {
		return false, nil
	}
	msg.OnceID = relayMsgID(to, msg)
	_, _, _, err := s.keepRelayLaterWithStatus(to, msg, s.relays.clock())
	return true, err
}

// queuedAs is msg taking queued message old's place: it has waited since old was queued.
func (msg relayMsg) queuedAs(old relayMsg) relayMsg {
	msg.QueuedAt, msg.Depth = old.QueuedAt, old.Depth
	return msg
}

// replacing is msg taking queued message old's place at now; it has waited since old queued (queuedAs), so repeated
func (msg relayMsg) replacing(old relayMsg, now time.Time) relayMsg {
	msg = msg.queuedAs(old)
	msg.DecisionAt = time.Time{}
	if msg.decisionWaiting() {
		if old.decisionWaiting() {
			msg.DecisionAt = old.DecisionAt
		} else {
			msg.DecisionAt = now.UTC()
		}
	}
	return msg
}
func (msg relayMsg) decisionSince() time.Time {
	return supervisequeue.DecisionSince(msg.DecisionAt, msg.QueuedAt, msg.At)
}
func (msg relayMsg) queuedSince() time.Time {
	return supervisequeue.QueuedSince(msg.QueuedAt, msg.At)
}
func (b *relayBook) holdLocked(to string, msg relayMsg, now time.Time, urgentRelay bool) time.Duration {
	limits := b.timings()
	turn, turnActive := b.ownerTurns[to]
	spoke, hasSpoke := b.st.Spoke[to]
	wait, expired := supervisequeue.RelayHoldWith(msg.Due, now, msg.Owner, turnActive, turn.working, turn.agyStatusUnknown, msg.failedStartWake(), msg.Tool == extensionEventTool, hasSpoke, turn.at, spoke, limits.start, limits.maxTurn, limits.present, msg.decisionWaiting(), msg.decisionSince(), limits.decision,
		msg.Tool == superviseTool, msg.queuedSince(), relaySupervisionMax, msg.Tool == "conversation_send" && relaypriority.RelaySkipsPresence(urgentRelay, msg.Priority), msg.Quote != nil)
	if expired {
		delete(b.ownerTurns, to)
	}
	return wait
}
func (b *relayBook) recordMsgFailedLocked(to string, msg relayMsg, at time.Time) {
	supervisequeue.SetNested(&b.msgFailedAt, to, relayMsgID(to, msg), at)
}

// msgBackoffLocked returns how long msg in conversation to still waits under relayRetryGap before it may be retried
func (b *relayBook) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}
func (b *relayBook) clearRetryLocked(id string) {
	b.holds.StopLocked(id)
	delete(b.stuck, id)
	delete(b.failedAt, id)
	delete(b.msgFailedAt, id)
	delete(b.msgBackoff, id)
	if len(b.st.Queue[id]) == 0 {
		delete(b.originChecked, id)
	}
	b.offline.Clear(id)
}
func (b *relayBook) msgBackoffLocked(to string, msg relayMsg, now time.Time) time.Duration {
	last, stuck := b.stuck[to]
	msgID := relayMsgID(to, msg)
	return supervisequeue.MsgBackoff(
		max(b.setup.Remaining(to, now), b.offline.Remaining(to, now)), relayRetryGap, b.msgBackoff[to][msgID],
		stuck && msg == last, b.failedAt[to], b.msgFailedAt[to][msgID], now,
	)
}

// pickLocked is the index of the message of conversation to's queue that goes in next: the best rank among those not
func (b *relayBook) pickLocked(to string, lead bool, now time.Time, urgentRelay bool) (i int, wait time.Duration) {
	q := b.st.Queue[to]
	last, hasStuck := b.stuck[to]
	items := make([]supervisequeue.RelayCandidate, len(q))
	for j, m := range q {
		lookAfter, backoff := m.LookAfter.Sub(now), b.msgBackoffLocked(to, m, now)
		if m.Withdrawn {
			lookAfter, backoff = 0, 0
		}
		items[j] = supervisequeue.NewRelayCandidate(max(b.holdLocked(to, m, now, urgentRelay), lookAfter, backoff), hasStuck && m == last, m.Owner, urgentRelay && relaypriority.QueueTier(m.Tool, m.Priority) < 2, m.rankInWith(lead, urgentRelay), m.queuedSince())
	}
	return supervisequeue.PickRelayIndex(items, now, relayRankMaxWait, urgentRelay)
}

// frontLocked moves message i of conversation to's queue to its head, where the message going in is (what replaces
func (b *relayBook) frontLocked(to string, i int) {
	q := b.st.Queue[to]
	if i <= 0 || i >= len(q) {
		return
	}
	msg := q[i]
	copy(q[1:i+1], q[:i])
	q[0] = msg
}

// ownerSpokeLocked notes that the owner sent conversation id a message at now; b.mu is held. It also arms the
func (b *relayBook) ownerSpokeLocked(id string, now time.Time, clientMsgID ...string) {
	if b.st.Spoke == nil {
		b.st.Spoke = map[string]time.Time{}
	}
	b.st.Spoke[id] = now.UTC()
	if b.ownerTurns == nil {
		b.ownerTurns = map[string]ownerTurn{}
	}
	turn := b.ownerTurns[id]
	turn.at = now.UTC()
	turn.clientMsgID = cmp.Or(clientMsgID...)
	turn.workingSinceInput = false
	turn.agyStatusUnknown = false
	b.ownerTurns[id] = turn
}

// ownerRoundsSeen walks a node's session list and releases owner-turn gates whose rounds are over (#6394). A
func (s *Service) ownerRoundsSeen(list []proto.Session) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ownerRoundsSeenLocked(list, b.clock())
}

// ownerRoundsSeenLocked is ownerRoundsSeen with b.mu held and the clock given (the unit tests construct a bare
func (b *relayBook) ownerRoundsSeenLocked(list []proto.Session, now time.Time) {
	limits := b.timings()
	b.drainTurns.Observe(list, now)
	if len(b.ownerTurns) == 0 {
		return
	}
	maps.DeleteFunc(b.ownerTurns, func(_ string, turn ownerTurn) bool {
		return now.Sub(turn.at) > limits.maxTurn
	})
	for i := range list { // by index: a range value copies every (large) session it passes
		c := &list[i]
		id, status := c.SessionID, c.Status
		turn, ok := b.ownerTurns[id]
		if !ok {
			continue
		}
		switch {
		case status == proto.StatusWorking:
			turn.working = true
			turn.workingSinceInput = true
		case status == proto.StatusDone || status == proto.StatusIdle || status == proto.StatusInterrupted || status == proto.StatusOffline:
			if turn.working || now.Sub(turn.at) > limits.start || supervisequeue.IdleParkedRuntimeQueue(*c) {
				delete(b.ownerTurns, id)
				continue
			}
		}
		turn.agyStatusUnknown = turn.workingSinceInput && status == proto.StatusUnknown && !c.Starting && c.SourceKind == proto.SourceRuntime && c.SourceInstanceID == proto.HostAgy && c.Agent == "agy"
		b.ownerTurns[id] = turn
	}
}

// ownersPresent is when the owner last spoke in each conversation they are present in at now: the 2-minute spoke
func (s *Service) ownersPresent(now time.Time) map[string]time.Time {
	b := &s.relays
	limits := b.timings()
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return nil
	}
	present := map[string]time.Time{}
	for id, spoke := range b.st.Spoke {
		if now.Sub(spoke) < limits.present {
			present[id] = spoke
		}
	}
	for id, turn := range b.ownerTurns {
		if now.Sub(turn.at) < limits.maxTurn && turn.at.After(present[id]) {
			present[id] = turn.at
		}
	}
	return present
}
func (limits relayTimings) runHold(present map[string]time.Time, t schedule.Task, due, now time.Time) time.Duration {
	id := t.RunSessionID
	if t.ContinuesSource() {
		id = t.SessionID
	}
	if id == "" {
		return 0
	}
	spoke, ok := present[id]
	return supervisequeue.RunHold(spoke, ok, due, now, limits.present, limits.decision)
}

// relayWaits: msg can't go into conversation to right now even though it is not running: others wait in its queue
func (s *Service) relayWaits(to string, msg relayMsg) bool {
	return s.relayWaitsWith(to, msg, false)
}
func (s *Service) relayWaitsWith(to string, msg relayMsg, urgentRelay bool) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return false
	}
	return b.replacingLocked(to) || len(b.st.Queue[to]) > 0 || b.holdLocked(to, msg, time.Now(), urgentRelay) > 0
}

// unresolvedSupervision reports whether msg is a supervision relay whose transcript outcome is not yet reconciled:
func (msg relayMsg) unresolvedSupervision() bool {
	return msg.Tool == superviseTool && (!msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero() || msg.Withdrawn)
}

// relayHasUnresolvedSupervision reports whether conversation to has a queued supervision relay whose transcript
func (s *Service) relayHasUnresolvedSupervision(to string) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return true
	}
	for _, m := range b.st.Queue[to] {
		if m.unresolvedSupervision() || m.Tool == superviseTool && !b.doubted[relayMsgID(to, m)].IsZero() {
			return true
		}
	}
	return false
}

// relayReplacing: conversation to is a background supervisor reserved for its replacement (supervise_round.go
func (s *Service) relayReplacing(to string) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.replacingLocked(to)
}
func (b *relayBook) startInflight() {
	b.inflightCount.Add(1)
	b.inflight.Add(1)
}
func (b *relayBook) endInflight() {
	b.inflightCount.Add(-1)
	b.inflight.Done()
}

// sameRelayHeadContent compares the message generation, ignoring only the attempt progress the draining writer saves
func sameRelayHeadContent(a, b relayMsg) bool {
	a.clearAttemptState()
	b.clearAttemptState()
	a.QueueAlerted, b.QueueAlerted = false, false
	return sameRelayValue(a, b)
}

// sameRelayValue compares persisted values, independent of JSON-cloned pointers and time locations or monotonic clocks.
func sameRelayValue(a, b relayMsg) bool {
	normalize := func(m relayMsg) relayMsg {
		m.At = m.At.Round(0).UTC()
		m.QueuedAt = m.QueuedAt.Round(0).UTC()
		m.DecisionAt = m.DecisionAt.Round(0).UTC()
		m.Due = m.Due.Round(0).UTC()
		m.WakeAt = m.WakeAt.Round(0).UTC()
		m.LookBy = m.LookBy.Round(0).UTC()
		m.TriedAt = m.TriedAt.Round(0).UTC()
		m.LookAfter = m.LookAfter.Round(0).UTC()
		m.DoubtedAt = m.DoubtedAt.Round(0).UTC()
		if m.Quote != nil {
			q := *m.Quote
			q.At = q.At.Round(0).UTC()
			m.Quote = &q
		}
		if m.Chat != nil {
			c := *m.Chat
			c.Sent = c.Sent.Round(0).UTC()
			m.Chat = &c
		}
		return m
	}
	return settingJSONEqual(normalize(a), normalize(b))
}

// relayDeliveryCoversHead reports a narrowly narrowed in-flight supervision head: the original send is still live, the
func relayDeliveryCoversHead(id string, current, sent relayMsg) bool {
	if sent.Tool != superviseTool || sent.Withdrawn || !current.Withdrawn || relayMsgID(id, current) != relayMsgID(id, sent) {
		return false
	}
	remaining, currentStructured := decodeDigestSignals(current.Signals)
	delivered, sentStructured := decodeDigestSignals(sent.Signals)
	if !currentStructured || !sentStructured {
		return false
	}
	for _, g := range remaining {
		if !slices.ContainsFunc(delivered, func(old superviseSignal) bool { return old.id() == g.id() && old.Key == g.Key }) {
			return false
		}
	}
	return true
}

// takeRelayHeadLocked removes msg when it is still the queue head and returns the withdrawn signals to replay.
func (s *Service) takeRelayHeadLocked(id string, msg relayMsg, replayOK bool) (replay []superviseSignal) {
	b := &s.relays
	q := b.st.Queue[id]
	if len(q) == 0 {
		return nil
	}
	covered := relayDeliveryCoversHead(id, q[0], msg)
	if !sameRelayHeadContent(q[0], msg) && !covered {
		return nil // another writer changed the head: this copy neither removed it nor owns its replay
	}
	if covered {
		// A confirmation re-durable-ized the remaining signals in case the in-flight original never landed. It did land,
		if signals, structured := decodeDigestSignals(msg.Signals); structured {
			ackSupervisePendingLocked(b.st.SupervisePending, signals)
			if len(b.st.SupervisePending) == 0 {
				b.st.SupervisePending = nil
			}
		}
	}
	if replayOK && msg.Withdrawn {
		if signals, structured := decodeDigestSignals(msg.Signals); structured {
			// A withdrawn head never delivered this copy. Restore only its remaining signals, atomically with removing the
			if b.st.SupervisePending == nil {
				b.st.SupervisePending = map[string]superviseSignal{}
			}
			for _, g := range signals {
				cur, exists := b.st.SupervisePending[g.id()]
				if !exists {
					cur = g
					b.st.SupervisePending[g.id()] = cur
				}
				replay = append(replay, cur)
			}
		}
	}
	b.st.Queue[id] = q[1:]
	msgID := relayMsgID(id, msg)
	delete(b.doubted, msgID) // durable and in-memory delivery evidence leave only with the actual head
	delete(b.placeholderGone, msgID)
	delete(b.permanentFails, msgID)
	supervisequeue.DeleteNested(b.msgFailedAt, id, msgID)
	supervisequeue.DeleteNested(b.msgBackoff, id, msgID)
	supervisequeue.DeleteNested(b.originChecked, id, msgID)
	if len(b.st.Queue[id]) == 0 {
		delete(b.st.Queue, id)
		delete(b.msgFailedAt, id)
		delete(b.msgBackoff, id)
	}
	return replay
}

// drainRelays delivers the next queued message to every conversation of the machine that is not running (called
func (s *Service) drainRelays(machine string, list []proto.Session) {
	if s.stopping.Load() {
		return
	}
	s.releaseHolds(list)
	if !s.autoSupervisionOn(context.Background()) {
		// A node that reconnects may still hold supervision input in its conversations' queues from before the switch was
		go s.cancelNodeSupervision(context.Background(), machine, slices.Clone(list))
	}
	// Avoid checking the logical owner of every listed session when there is nothing to deliver.
	// Recheck under the lock after the lookups, since the queue can change while it is unlocked.
	b := &s.relays
	b.mu.Lock()
	empty := !s.relayLocked(context.Background()) || len(b.st.Queue) == 0
	quiet := b.setup.UnconfirmedRestDue(list, time.Now(), supervisequeue.UnconfirmedRestAfter) // a message that may not have gone in, told once (#38479)
	b.mu.Unlock()
	for _, c := range quiet {
		go s.reportRelaySetupHeld(context.Background(), machine, c.SessionID, supervisequeue.InputUnconfirmed, nil)
	}
	if empty {
		return
	}
	ctx := context.Background()
	cfg := s.settings(ctx)
	leads := s.queueLeads(ctx)
	pendingIx := s.pendingInteractions()
	placeholders := make([]bool, len(list))
	undeliveredWaiting := make([]bool, len(list))
	views := make([]reconcile.ExecutionView, len(list))
	for i := range list {
		if list[i].LogicalPlaceholder {
			placeholders[i] = true
		} else if list[i].Assistant && list[i].Cwd == "" && list[i].Space == "" {
			placeholders[i] = s.logicalHistory().IsLogicalOfflineRow(list[i])
		}
		undeliveredWaiting[i] = s.keptMessages().HasWaiting(list[i].SessionID) || s.logicalHistory().DirectionClearInProgress(ctx, machine, list[i].SessionID) || s.isShadowedAssistant(cfg, machine, list[i].SessionID)
		views[i] = s.conversationExecutionViewWith(ctx, machine, list[i].SessionID, list[i], false, pendingIx, false)
	}
	b.mu.Lock()
	if !s.relayLocked(context.Background()) || len(b.st.Queue) == 0 {
		b.mu.Unlock()
		return
	}
	type dueRelay struct {
		id          string
		background  bool // the list used for this try showed background work
		placeholder bool // the receiver's active physical segment was not yet in the node's session list
		parkedQueue bool // the idle receiver still holds a parked non-relayed runtime queue
	}
	var due []dueRelay
	var pending []string
	held := map[string]time.Duration{}
	now := b.clock()
	b.ownerRoundsSeenLocked(list, now)
	for i, c := range list {
		id := c.SessionID
		if len(b.st.Queue[id]) == 0 || b.replacingLocked(id) || undeliveredWaiting[i] {
			continue
		}
		if b.draining[id] {
			continue
		}
		if wait := b.drainTurns.Remaining(id, now); wait > 0 {
			held[id] = wait
			continue
		}
		placeholder := placeholders[i]
		if !placeholder && (b.placeholderWait[id] || (c.Status != proto.StatusOffline && b.offline.Clear(id))) {
			delete(b.placeholderWait, id)
			delete(b.failedAt, id)
			delete(b.msgFailedAt, id)
			delete(b.msgBackoff, id)
			delete(b.stuck, id)
		}
		background := backgroundRunning(c)
		sawWork, waiting := b.roleChange[id]
		if waiting && (c.Status == proto.StatusWorking || c.Starting || background) {
			// A role-change refusal is an event gate, not a poll: the first list with all of the old process's work over
			b.roleChange[id] = true
			continue
		}
		if c.Status == proto.StatusWorking || c.Starting {
			// The normal drain owns the single timer for rate-limited relays.
			ready := false
			for _, m := range b.st.Queue[id] {
				if m.readyInTurn(now) {
					ready = true
				}
				if wait := m.Due.Sub(now); m.Tool == "conversation_send" && wait > 0 && (held[id] == 0 || wait < held[id]) {
					held[id] = wait
				}
			}
			if ready && !s.a2aInTurn.Busy(id) {
				pending = append(pending, id)
			}
			continue
		}
		if views[i].SuppressDirectSend() {
			continue
		}
		if s.a2aInTurn.Busy(id) {
			held[id] = time.Second
			continue
		}
		if waiting && sawWork {
			delete(b.roleChange, id)
			delete(b.failedAt, id) // work completion is the retry event; do not add another gap after it
			delete(b.msgFailedAt, id)
			delete(b.msgBackoff, id)
			waiting = false
		}
		parkedQueue := supervisequeue.IdleParkedRuntimeQueue(c)
		if !parkedQueue {
			for j := range b.st.Queue[id] {
				supervisequeue.RecheckExpiredReceipt((*relayMessage)(&b.st.Queue[id][j]), now, relayDeliveryQueuedMaxWait)
			}
		}
		i, wait := b.pickLocked(id, leads[id], now, cfg.UrgentRelay)
		if i < 0 {
			held[id] = wait
			continue
		}
		if parkedQueue {
			q := b.st.Queue[id]
			altIdx, altWait := supervisequeue.SelectForParkedRuntimeQueue(len(q), i, now, func(j int) (bool, bool, time.Time) {
				return q[j].Withdrawn, q[j].DeliveryQueued, q[j].LookAfter
			})
			if altIdx < 0 {
				if altWait > 0 {
					held[id] = altWait
				}
				continue
			}
			i = altIdx
		}
		if msg := b.st.Queue[id][i]; supervisequeue.HoldForSessionInto(held, id, &c, msg.Tool == superviseTool, msg.Continuation, now) {
			continue
		}
		last, stuck := b.stuck[id]
		if waiting || (stuck && b.st.Queue[id][i] == last) {
			// A role-change refusal belongs to the conversation: pickLocked passing over b.stuck must not let two
			want := max(relayRetryGap, b.msgBackoff[id][relayMsgID(id, b.st.Queue[id][i])])
			if gap := want - now.Sub(b.failedAt[id]); gap > 0 {
				held[id] = gap
				continue
			}
		}
		b.frontLocked(id, i)
		writerlease.SetMapEntry(&b.draining, id, true)
		writerlease.EnsureMap(&b.drainActive)
		b.drainActive[id]++
		b.drainTurns.Begin(id)
		due = append(due, dueRelay{id: id, background: background, placeholder: placeholder, parkedQueue: parkedQueue})
	}
	for range due {
		b.startInflight()
	}
	b.mu.Unlock()
	for _, id := range pending {
		s.signalInTurn(ctx, machine, id)
	}
	for id, wait := range held {
		s.drainAfter(machine, id, wait)
	}
	for _, next := range due {
		go func(id string, background, placeholder, parkedQueue bool) {
			defer b.endInflight()
			defer func() {
				b.mu.Lock()
				if b.drainActive[id] <= 1 {
					delete(b.drainActive, id)
				} else {
					b.drainActive[id]--
				}
				b.mu.Unlock()
			}()
			// A transfer must finish before a supervision drain selects its routing state.
			s.supervise.routingMu.RLock()
			defer s.supervise.routingMu.RUnlock()
			b.mu.Lock()
			q := b.st.Queue[id]
			if len(q) == 0 {
				delete(b.draining, id)
				b.drainTurns.End(id, false, b.clock(), 0)
				b.mu.Unlock()
				return
			}
			msg := q[0]
			original := msg
			b.mu.Unlock()
			fenced, unfence := s.writerLease.Bind(context.Background()) // what it sends ends with the lease fence
			ctx, cancel := context.WithTimeout(fenced, 90*time.Second)
			// A needs notice may have been answered on the phone after it queued while the agent's node still
			// A pending refusal owns only a receipt. Withdrawal and transcript
			// reconciliation cannot retire or resend it before that write.
			receiptOnly := msg.ReviewRefusal != assistantwire.TaskResultPending
			stale, keep := !receiptOnly && (msg.Withdrawn || s.chatReplyStale(ctx, msg)), receiptOnly
			if !stale && msg.Tool == noticeTool && msg.Signals != "" {
				// A resolved association retires its notice even when a previous send is in doubt.
				if signals, valid := decodeDigestSignals(msg.Signals); valid && len(signals) == 1 && signals[0].DeliveryAssociationPR != "" {
					if task, found, err := s.todo(ctx, signals[0].Todo); err == nil && found {
						stale = s.deliveryAssociationResolved(ctx, task, signals[0].DeliveryAssociationPR)
					}
				}
			}
			if !stale && msg.standalonePermission() {
				// A restored card gets a fresh route. An old wake must leave before its
				_, pending := s.pendingStandalonePermission(id, msg, time.Now())
				stale = !pending
			}
			if !stale && msg.Tool == noticeTool && msg.State == "needs" {
				// The loading read covers a hub restart whose first drain runs before the todos were read in:
				if t, ok, _ := s.todo(ctx, msg.From); ok && t.Quiet {
					if waits, known := s.taskNeedsRecheck(ctx, t); !known {
						keep = true
					} else if !waits {
						stale = true
					}
				}
			}
			var err error
			var retry time.Duration
			landed := false
			previousLooks := msg.Looks
			wasDeliveryQueued := msg.DeliveryQueued
			if !stale && !keep && (!msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero()) {
				if msg.TriedAt.IsZero() {
					msg.TriedAt = msg.DoubtedAt
				}
				var lookWait time.Duration
				landed, lookWait = s.lookForRelay(machine, id, &msg)
				if !landed && (msg.DeliveryQueued || msg.Looks < relayLookLimit) {
					keep, retry = true, lookWait
				}
			}
			// Once a queued delivery ages past relayDeliveryQueuedMaxWait, recheck supervision staleness immediately
			if !stale && keep && !landed && wasDeliveryQueued && !msg.DeliveryQueued && msg.Tool == superviseTool {
				checked, digestStale, digestKeep, _ := s.recheckQueuedDigestDetailed(ctx, id, original)
				if digestStale {
					stale, keep, retry = true, false, 0
				} else if !digestKeep {
					updated := checked
					updated.TriedAt = msg.TriedAt
					updated.Looks = msg.Looks
					updated.LookAfter = msg.LookAfter
					updated.DeliveryQueued = msg.DeliveryQueued
					original, msg = checked, updated
				}
			}
			suppressed := false       // it was not sent because automatic supervision messages are off (supervise_switch.go)
			confirmExhausted := false // an unconfirmed supervision head hit supervisionConfirmRetryLimit and is retired
			validationDeferred := false
			if !stale && !keep && !landed && msg.Tool == superviseTool {
				var checked relayMsg
				var triedMismatch bool
				checked, stale, keep, triedMismatch = s.recheckQueuedDigestDetailed(ctx, id, original)
				validationDeferred = keep && !triedMismatch
				if !stale && !keep {
					original, msg = checked, checked
				} else if triedMismatch {
					if previousLooks < relayLookLimit {
						// First pass reaching relayLookLimit: keep the exact uncertain payload and schedule a follow-up look.
						retry = relayLookGap
					} else {
						msg.ConfirmFails++
						if msg.ConfirmFails >= supervisionConfirmRetryLimit {
							confirmExhausted = true
							stale, keep, retry = true, false, 0
						} else {
							retry = relayLookGap
						}
					}
				}
			}
			if !stale && !keep && !landed && msg.Tool == prFollowupTool {
				// Pre-upgrade queued follow-ups also become quiet. A delivery
				quiet := msg
				quiet.OnceID = relayMsgID(id, original)
				_, stale = s.keepRelayLater(id, quiet)
				keep = !stale
				if keep {
					retry = relayRetryGap
				}
			}
			var compactDeferred, compactTracked bool
			if !stale && !keep && !landed && !mainBackgroundHoldApplies(s.settings(ctx), id, msg) {
				if wait, hold, tracked := s.maybeCompactMainBeforeRelay(ctx, machine, id, msg, true); hold {
					keep, retry, compactDeferred, compactTracked = true, wait, true, tracked
				}
			}
			if !stale && !keep && !landed && (parkedQueue || s.targetIdleParkedRuntimeQueue(machine, id)) {
				// Target still has a parked non-relayed runtime queue while idle: keep the head queued
				// without re-sending into the parked queue until the session's queue moves or clears.
				keep = true
			}
			if !stale && !keep && !landed {
				msg, retry, err = s.tryQueuedApprovalRelay(ctx, machine, id, &original)
				keep = retry > 0
				if relaySuppressed(err) { // restored after a restart or a reconnect, or left by a withdrawal that did not reach it
					stale, suppressed, keep, retry, err = true, true, false, 0, nil // leaves unsent: nothing replayed, nobody pushed
				} else if errors.Is(err, errSupervisionConfirmExhausted) {
					confirmExhausted = true
					stale, keep, retry, err = true, false, 0, nil
				} else if errors.Is(err, errStandalonePermissionStale) {
					stale, err = true, nil
				}
			}
			lost := errors.Is(context.Cause(ctx), db.ErrWriterLeaseLost)
			cancel()
			unfence()
			if lost && (err != nil || stale || keep) { // the fence ended before it was sent: the queue stays as it was
				b.mu.Lock()
				delete(b.draining, id)
				b.drainTurns.End(id, false, b.clock(), 0)
				s.drainAfterLocked(machine, id, relayRetryGap) // nothing while stopping: the next manager sends it
				b.mu.Unlock()
				return
			}
			// Withdrawing the text does not erase an earlier send's outcome. If its in-doubt line has since landed, the
			landed = landed || !receiptOnly && msg.Withdrawn && s.relayLanded(machine, id, msg)
			// What the failure says (relayFailureOf): refused for good, it leaves the queue once unless its kind keeps it
			var failure relayFailure
			refused, stays := false, false
			var then func(context.Context)
			if receiptOnly {
				if s.saveReviewRefusal(context.Background(), id, msg, msg.ReviewRefusal) {
					stale, keep, refused = true, false, true
					if !msg.Withdrawn {
						then = func(ctx context.Context) {
							s.reportRelayRefused(ctx, machine, id, superviseTool, proto.CodeOrchestratorOverrideUnsupported)
						}
					}
				} else {
					retry = relayWriteBackoff
				}
			} else if confirmExhausted {
				s.logf("relay to %s: supervision send unconfirmed after %d confirmation cycle(s); retiring stuck queue head", short(id), msg.ConfirmFails)
				then = func(ctx context.Context) {
					s.markRelayTaskResultOutcome(ctx, msg, assistantwire.TaskResultUnconfirmed)
					s.reportSupervisionUnconfirmed(ctx, machine, id)
				}
			}
			var backoff time.Duration
			if err != nil && !keep {
				failure = relayFailureOf(err)
				msg.InterruptAttempted = msg.InterruptAttempted || supervisequeue.IsSteerTimeout(err) // persist for dequeue retry (#33624 R2-Q6)
				if failure == relayFailedRefused {
					refused = true
					stays, then = s.relayRefused(machine, id, &msg, err)
				} else if failure != relayFailedInDoubt && failure != relayFailedGone {
					permCode, perm := relayPermanentRPCError(err)
					msgID := relayMsgID(id, msg)
					b.mu.Lock()
					delay, fails := supervisequeue.RelayRetryDelay(&b.permanentFails, msgID, failure, perm, relayRetryGap, b.msgBackoff[id][msgID])
					b.mu.Unlock()
					if perm && fails >= relayPermanentMaxRetries {
						s.logf("relay to %s: permanent RPC error (%s) persisted after %d attempts (%v); stopping delivery", short(id), permCode, fails, err)
						failure = relayFailedRefused
						refused = true
						stays, then = s.relayRefused(machine, id, &msg, &rpc.Error{Code: permCode, Message: err.Error()})
					} else {
						backoff = delay
						retry = max(retry, delay)
					}
				}
				if stays && msg.ReviewRefusal != assistantwire.TaskResultPending {
					retry = relayWriteBackoff
				}
			}
			deferGone := false
			if err != nil && !keep && failure == relayFailedGone && placeholder {
				b.mu.Lock()
				writerlease.EnsureMap(&b.placeholderGone)
				msgID := relayMsgID(id, msg)
				b.placeholderGone[msgID]++
				deferGone = b.placeholderGone[msgID] < relayPlaceholderGoneRetries
				b.mu.Unlock()
			}
			leaves := stale || refused && !stays || !keep && (err == nil || (failure == relayFailedGone && !deferGone))
			// A deterministic session_not_found is classified Refused (not Gone), so the
			cardSessionMissing := leaves && err != nil && msg.Card != "" && supervisequeue.CardSessionMissing(err)
			if leaves && err != nil && (failure == relayFailedGone || cardSessionMissing) {
				// Dropped: a hand-over it carried will not be tried again, marked before the queue without it is saved.
				s.handoverEnded(msg.Handover, handoverGone)
				switch {
				case msg.Tool == "conversation_send" || msg.Tool == "conversation_new":
					then = func(ctx context.Context) { s.tellRelayRefused(ctx, machine, id, msg, handoverGone) }
				case msg.Tool == superviseTool:
					then = func(ctx context.Context) { s.markRelayTaskResultOutcome(ctx, msg, assistantwire.TaskResultUnconfirmed) }
				case msg.Tool == askAnswerTool && !strings.HasPrefix(msg.From, approvalResultFrom):
					// Preserve an owner's card answer when a side conversation is gone by moving it to the main conversation,
					here := s.settings(context.Background())
					if here.Main != "" && here.Main != id && s.moveRelay(here.Main, msg) {
						mainMachine := here.mainRouteMachine()
						then = func(ctx context.Context) {
							s.publish(ctx)
							if c, ok := s.session(ctx, mainMachine, here.Main); ok && c.Status != proto.StatusWorking && !c.Starting {
								s.drainRelays(mainMachine, []proto.Session{c})
							}
						}
					}
				case msg.Card != "":
					// A routed internal card whose reviewer vanished: atomically re-resolve CURRENT ownership (lead1 if
					if fb := s.fallbackGoneCardReviewerCurrentOutcome(context.Background(), machine, id, msg); fb.committed {
						dst, dstMachine := fb.dst, fb.machine
						then = func(ctx context.Context) {
							s.publish(ctx)
							if c, ok := s.session(ctx, dstMachine, dst); ok && c.Status != proto.StatusWorking && !c.Starting {
								s.drainRelays(dstMachine, []proto.Session{c})
							}
						}
					} else if fb.retryable {
						// The replacement's durable commit failed: keep the old head (leaves=false) so it is retried and
						// the old queue is not emptied. The fallback already rolled route/queue back.
						leaves = false
					}
				}
			}
			b.mu.Lock()
			delete(b.draining, id)
			// An inline answer may have committed while this send was in flight. Apply its result to the loaded queue.
			if !b.loaded {
				reloadCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				loaded := s.relayLocked(reloadCtx)
				cancel()
				if !loaded {
					b.drainTurns.End(id, false, b.clock(), 0)
					s.drainAfterLocked(machine, id, relayRetryGap)
					b.mu.Unlock()
					return
				}
			}
			delete(b.stuck, id)
			delete(b.failedAt, id)
			delete(b.roleChange, id)
			delete(b.placeholderWait, id)
			if (err == nil && !stale && !keep) || landed {
				delete(b.msgFailedAt, id)
				delete(b.msgBackoff, id)
				delete(b.permanentFails, relayMsgID(id, msg))
				b.setup.Clear(id)
				b.offline.Clear(id)
				if next, cleared := supervisequeue.ClearSetupNotice(b.st.SetupNotified, id); cleared {
					b.st.SetupNotified = next
					if !leaves {
						s.saveRelayBestEffortLocked()
					}
				}
			}
			recheckOrigin := false
			offlineHandled, offlineLog := false, ""
			if err != nil && !keep && !leaves && failure != relayFailedInDoubt {
				now := b.clock()
				writerlease.SetMapEntry(&b.failedAt, id, now)
				b.recordMsgFailedLocked(id, msg, now)
				if supervisequeue.UsesSetupBackoff(failure, err) {
					setupWait, notify := s.recordSetupFailureLocked(machine, id, err, now)
					retry = max(retry, setupWait)
					then = supervisequeue.ChainCtxFunc(then, notify)
				} else if failure == relayFailedNotNow {
					code, _ := relayErrCode(err)
					if d, line, ok := b.offline.RecordIfOffline(short(id), id, err, code, CodeMachineOffline, relayRetryGap, now); ok {
						retry, offlineLog, offlineHandled = max(retry, d), line, true
					}
				}
				msgID := relayMsgID(id, msg)
				recheckOrigin = failure == supervisequeue.FailureOriginUnavailable && !b.originChecked[id][msgID]
				if recheckOrigin {
					supervisequeue.SetNested(&b.originChecked, id, msgID, true)
				}
				if backoff > 0 {
					supervisequeue.SetNested(&b.msgBackoff, id, msgID, backoff)
				} else {
					supervisequeue.DeleteNested(b.msgBackoff, id, msgID)
				}
				if placeholder {
					writerlease.SetMapEntry(&b.placeholderWait, id, true)
					if deferGone && retry == 0 {
						retry = relayRetryGap
					}
				}
				if roleChangeBusy(err) {
					// If this try's own list already showed background work, the next all-idle list is its completion
					writerlease.SetMapEntry(&b.roleChange, id, background)
				}
			}
			taken := false
			var replay []superviseSignal
			if leaves {
				beforeRetirement := cloneRelayState(b.st)
				queuedBefore := len(b.st.Queue[id])
				replay = s.takeRelayHeadLocked(id, msg, !landed && !refused && !suppressed && !confirmExhausted)
				taken = len(b.st.Queue[id]) < queuedBefore
				if taken {
					if saveErr := s.saveRelayLocked(); saveErr != nil {
						// A lost commit reply is ambiguous. Reload before selecting again; never announce a durable removal.
						b.st = beforeRetirement
						b.loaded = false
						taken, replay = false, nil
						s.drainAfterLocked(machine, id, relayWriteBackoff)
					} else if slices.ContainsFunc(b.st.Queue[id], func(m relayMsg) bool { return relayMsgID(id, m) == relayMsgID(id, msg) }) {
						// CAS replay preserved a concurrently changed content generation under the same delivery identity.
						taken, replay = false, nil
						s.logf("relay to %s: head changed during retirement save; reselecting after %s", short(id), relayWriteBackoff)
						s.drainAfterLocked(machine, id, relayWriteBackoff)
					} else {
						if !stale && (err == nil || landed) && msg.Tool == superviseTool && msg.Signals != "" {
							b.deliveredSupervise.Record(id, digestSignalKeys(msg.Signals), b.clock())
						}
						s.logf("relay to %s: queue head retired and saved", short(id))
					}
				} else if len(b.st.Queue[id]) > 0 {
					// Another writer replaced the head while this send was outside the lock. The current head still needs
					s.logf("relay to %s: head changed before retirement; reselecting after %s", short(id), relayWriteBackoff)
					s.drainAfterLocked(machine, id, relayWriteBackoff)
				}
			} else {
				if q := b.st.Queue[id]; len(q) > 0 && sameRelayValue(q[0], original) && !sameRelayValue(q[0], msg) {
					q[0] = msg
					s.saveRelayBestEffortLocked()
				}
				if !compactDeferred {
					b.stuck[id] = msg // the next drain takes another one first (pickLocked)
				}
			}
			if validationDeferred && len(b.st.Queue[id]) > 1 {
				now := b.clock()
				b.recordMsgFailedLocked(id, msg, now)
				// The selected digest waits while the queue considers any eligible siblings.
				_, wait := b.pickLocked(id, leads[id], now, cfg.UrgentRelay)
				s.drainAfterLocked(machine, id, wait)
			} else if retry > 0 {
				s.drainAfterLocked(machine, id, retry)
			} else if err != nil && !keep && !leaves && !refused && failure != relayFailedInDoubt && relayRetryGap > 0 {
				s.drainAfterLocked(machine, id, relayRetryGap)
			}
			moreQueued := len(b.st.Queue[id]) > 0
			accepted := taken && moreQueued && err == nil && !stale && !landed
			turnEndedDuringDrain := b.drainTurns.End(id, accepted, b.clock(), relayRetryGap)
			headGone := taken || (stale && !slices.ContainsFunc(b.st.Queue[id], func(m relayMsg) bool { return relayMsgID(id, m) == relayMsgID(id, msg) }))
			b.mu.Unlock()
			if compactTracked && !s.mainAutoCompactInFlight(machine, id) {
				s.drainAfter(machine, id, 0)
			}
			if len(replay) > 0 {
				s.restoreDigest(replay, time.Time{}, time.Time{})
			}
			if taken && !stale && err == nil {
				s.availability().AvailQueueDelivered(machine, id, relayKind(msg), msg.QueuedAt, msg.Depth, time.Now())
			}
			if headGone && (stale || confirmExhausted || refused || (err != nil && failure == relayFailedGone)) && msg.holdsSupervisionTurn() {
				s.dropPendingSupervisionHold(context.Background(), id, relayMsgID(id, msg))
			}
			if headGone {
				s.publish(context.Background()) // it no longer shows waiting
			}
			if (confirmExhausted || stale && msg.Tool == superviseTool) && headGone {
				s.schedulePendingSupervision() // unblock supervision signals that waited behind the retired head
			}
			if suppressed {
				s.logf("relay to %s: supervision message suppressed, automatic supervision messages are off", short(id))
			}
			if then != nil {
				then(context.Background())
			}
			if stale || refused && !stays || (taken && err == nil && moreQueued && turnEndedDuringDrain) {
				if list, err := s.sessions(context.Background(), machine); err == nil {
					s.drainRelays(machine, list) // a message queued behind the stale, refused, or already-finished turn is due as well
				}
			} else if !keep && err != nil && !refused { // relayRefused logged a refusal
				if recheckOrigin {
					s.reconcileRelayOrigin(machine, id)
				}
				if line := supervisequeue.RelayFailureLog(short(id), err, offlineHandled, offlineLog, backoff, relayRetryGap); line != "" {
					s.logf("%s", line)
				}
			}
		}(next.id, next.background, next.placeholder, next.parkedQueue)
	}
}

// drainIfIdle rechecks conversation id on machine after queueing a relay when the caller saw it working or starting:
func (s *Service) drainIfIdle(ctx context.Context, machine, id string) {
	if machine == "" || id == "" {
		return
	}
	if c, ok := s.session(ctx, machine, id); ok && c.Status != proto.StatusWorking && !c.Starting {
		s.ownerRoundsSeen([]proto.Session{c}) // an observed idle boundary also releases a missed owner-turn end
		s.drainRelays(machine, []proto.Session{c})
	}
}
func (s *Service) recordSetupFailureLocked(machine, id string, err error, now time.Time) (time.Duration, func(context.Context)) {
	code := supervisequeue.SetupErrorCode(err)
	b := &s.relays
	wait := b.setup.Record(id, machine, code, relayRetryGap, supervisequeue.SetupBackoffMaxFor(code, relaySetupBackoffMax), now)
	if !supervisequeue.SetupNoticeDue(code, b.setup.Fails(id)) || !s.relayLocked(context.Background()) {
		return wait, nil
	}
	next, newly := supervisequeue.MarkSetupNotice(b.st.SetupNotified, id, code)
	if !newly {
		return wait, nil
	}
	b.st.SetupNotified = next
	s.saveRelayBestEffortLocked()
	return wait, func(ctx context.Context) { s.reportRelaySetupHeld(ctx, machine, id, code, err) }
}
func (s *Service) scheduleQueuedRetry(machine, id string, err error) {
	if machine == "" || id == "" || err == nil {
		return
	}
	if supervisequeue.UsesSetupBackoff(relayFailureOf(err), err) {
		b := &s.relays
		b.mu.Lock()
		now := b.clock()
		wait, notify := s.recordSetupFailureLocked(machine, id, err, now)
		if b.failedAt != nil {
			b.failedAt[id] = now
		}
		if wait > 0 {
			s.drainAfterLocked(machine, id, wait)
		}
		b.mu.Unlock()
		if notify != nil {
			go notify(context.Background())
		}
		return
	}
	if relayRetryGap > 0 {
		s.drainAfter(machine, id, relayRetryGap)
	}
}
func (s *Service) resumeSetupRelays(ctx context.Context, machine, sid string, clearNotice bool) {
	b := &s.relays
	b.mu.Lock()
	if !clearNotice && b.setup.Len() == 0 {
		b.mu.Unlock()
		return
	}
	match := func(conv, recordedMachine string) bool {
		if sid != "" {
			return conv == sid
		}
		return machine == "" || recordedMachine == "" || s.sameMachine(recordedMachine, machine)
	}
	convs, machines := b.setup.ClearMatching(sid, match)
	if clearNotice && s.relayLocked(ctx) && len(b.st.SetupNotified) > 0 {
		changed := false
		for _, conv := range slices.Collect(maps.Keys(b.st.SetupNotified)) {
			if match(conv, "") {
				var c bool
				b.st.SetupNotified, c = supervisequeue.ClearSetupNotice(b.st.SetupNotified, conv)
				changed = changed || c
			}
		}
		if changed {
			s.saveRelayBestEffortLocked()
		}
	}
	type wakeTarget struct{ id, machine string }
	var wake []wakeTarget
	for i, id := range convs {
		b.clearRetryLocked(id)
		if b.loaded && len(b.st.Queue[id]) > 0 && !b.draining[id] {
			wake = append(wake, wakeTarget{id: id, machine: machines[i]})
		}
	}
	b.mu.Unlock()
	for _, w := range wake {
		if m := cmp.Or(w.machine, s.conversationMachine(ctx, w.id, ""), s.settings(ctx).MachineID); m != "" {
			s.drainAfter(m, w.id, 0)
		}
	}
}
func (s *Service) hasNonPreemptibleQueuedRelay(id string) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.draining[id] {
		return true
	}
	if !s.relayLocked(context.Background()) {
		return false
	}
	for _, msg := range b.st.Queue[id] {
		if !isMainAutoCompactPreemptibleRelay(msg, true) {
			return true
		}
	}
	return false
}

// drainAfter drains conversation id's queue once more in wait, when the hold on what waits there ends. One timer per
func (s *Service) drainAfter(machine, id string, wait time.Duration) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	s.drainAfterLocked(machine, id, wait)
}
func (s *Service) drainAfterLocked(machine, id string, wait time.Duration) {
	if s.stopping.Load() {
		return
	}
	b := &s.relays
	b.holdCallbacks.ScheduleLocked(&b.mu, b.holds, id, wait, func() {
		if !s.stopping.Load() {
			s.drainConversations(machine, []string{id})
		}
	})
}

// drainConversations drains the queues of machine's conversations ids as its list has them now. A list that can't
func (s *Service) drainConversations(machine string, ids []string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	list, err := s.sessions(ctx, machine)
	if err != nil {
		s.logf("relay: held messages of %d conversation(s) wait on: %v", len(ids), err)
		return false
	}
	s.ownerRoundsSeen(list)
	if !s.retractConfirmedStartUnknowns(ctx, list) {
		return false
	}
	list = slices.DeleteFunc(slices.Clone(list), func(c proto.Session) bool { return !slices.Contains(ids, c.SessionID) })
	s.drainRelays(machine, list)
	return true
}

// drainHeldRelays recovers queues whose timers were lost on restart, missed a session-list edge, or could not read
func (s *Service) drainHeldRelays(ctx context.Context, now time.Time) {
	s.escalateStaleSupervisorRelays(ctx, now)
	s.recheckSetupBlockedSupervision(ctx)
	here := s.settings(ctx)
	leads := s.queueLeads(ctx)
	b := &s.relays
	limits := b.timings()
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return
	}
	var due []string
	pruned := false
	var wakeMoves []struct {
		to  string
		msg relayMsg
	}
	for id, q := range b.st.Queue {
		if b.draining[id] {
			continue // the in-flight attempt owns the head and its outcome
		}
		// Reserved mid-migration/fallback: route does not yet match owner, so the standalone-permission prune would delete the valid card relay; skip prune and selection.
		if b.replacingLocked(id) {
			continue
		}
		kept := make([]relayMsg, 0, len(q))
		for _, m := range q {
			if !m.standalonePermission() {
				kept = append(kept, m)
				continue
			}
			if _, pending := s.pendingStandalonePermission(id, m, now); pending {
				kept = append(kept, m)
				continue
			}
			// Not bound to this queue: if the SAME occurrence is live on another rung, migrate the unique wake there
			if cur, _, live := s.standaloneWakeLiveRung(m, now); live && cur != "" && cur != id {
				wakeMoves = append(wakeMoves, struct {
					to  string
					msg relayMsg
				}{cur, m})
				pruned = true
				continue
			}
			pruned = true
		}
		if len(kept) != len(q) {
			if len(kept) == 0 {
				delete(b.st.Queue, id)
				continue
			}
			b.st.Queue[id] = kept
		}
		if b.replacingLocked(id) {
			continue
		}
		// A live timer may still reflect a working owner's safety deadline after its turn ended and the
		if i, _ := b.pickLocked(id, leads[id], now, here.UrgentRelay); i >= 0 || b.ownerTurns[id].working {
			due = append(due, id)
		}
	}
	// Apply wake migrations to their live rung queues under the same r.mu acquisition; dedup by delivery identity.
	for _, wm := range wakeMoves {
		id := relayMsgID(wm.to, wm.msg)
		if !slices.ContainsFunc(b.st.Queue[wm.to], func(m relayMsg) bool { return relayMsgID(wm.to, m) == id }) {
			b.st.Queue[wm.to] = append(b.st.Queue[wm.to], wm.msg)
		}
	}
	for id, spoke := range b.st.Spoke {
		if len(b.st.Queue[id]) == 0 && now.Sub(spoke) >= limits.present {
			delete(b.st.Spoke, id)
		}
	}
	if pruned {
		s.saveRelayBestEffortLocked()
	}
	b.mu.Unlock()
	if pruned {
		s.publish(ctx)
	}
	if len(due) > 0 {
		byMachine := map[string][]string{}
		for _, id := range due {
			machine := s.conversationMachine(ctx, id, "")
			if machine == "" {
				machine = here.MachineID
			}
			if machine == "" {
				continue
			}
			byMachine[machine] = append(byMachine[machine], id)
		}
		var drained []string
		for machine, ids := range byMachine {
			if s.drainConversations(machine, ids) {
				drained = append(drained, ids...)
			}
		}
		if len(drained) > 0 {
			b.mu.Lock()
			for _, id := range drained {
				if _, turning := b.ownerTurns[id]; turning {
					continue
				}
				if spoke, ok := b.st.Spoke[id]; ok && now.Sub(spoke) >= limits.present {
					delete(b.st.Spoke, id) // handed on: a delivery that fails waits for the list to change, as ever
				}
			}
			b.mu.Unlock()
		}
	}
	s.sweepRelayQueueAlerts(ctx, now)
}
func (s *Service) sweepRelayQueueAlerts(ctx context.Context, now time.Time) {
	here := s.settings(ctx)
	mins := relaypriority.AlertMinutesOf(here.RelayQueueAlertMinutes)
	if mins <= 0 {
		return
	}
	now = now.Round(0)
	threshold := time.Duration(mins) * time.Minute
	type alertItem struct {
		to, from, excerpt, attemptWait string
		idx, pos, total                int
		queuedAt                       time.Time
		waited                         time.Duration
		ownerTurn, rateLimit           bool
	}
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) || len(b.st.Queue) == 0 {
		b.mu.Unlock()
		return
	}
	var alerts []alertItem
	for to, q := range b.st.Queue {
		for j := range q {
			if j == 0 && b.draining[to] {
				continue
			}
			m := &q[j]
			if !relaypriority.RelayAlertDue(m.Tool, m.From, to, m.NoWake, m.Withdrawn, m.QueueAlerted, m.queuedSince(), now, threshold) {
				continue
			}
			m.QueueAlerted = true
			queued, limited := m.queuedSince().Round(0), m.Due.Round(0).After(now)
			alerts = append(alerts, alertItem{to: to, from: m.From, excerpt: clip(oneLine(m.Text), 120), attemptWait: m.attemptWaitKey(), idx: j, pos: j + 1, total: len(q), queuedAt: queued, waited: now.Sub(queued),
				ownerTurn: !limited && b.holdLocked(to, *m, now, here.UrgentRelay) > 0, rateLimit: limited})
		}
	}
	if len(alerts) == 0 {
		b.mu.Unlock()
		return
	}
	if err := s.saveRelayLocked(); err != nil {
		for _, a := range alerts {
			if q := b.st.Queue[a.to]; a.idx < len(q) {
				q[a.idx].QueueAlerted = false
			}
		}
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()
	lang, loc, promptLang := s.lang(ctx), s.location(ctx), answerLanguage(s.hello(ctx).Locale)
	for _, a := range alerts {
		machine := s.conversationMachine(ctx, a.to, "")
		if machine == "" {
			machine = here.MachineID
		}
		name, running, starting, offline := short(a.to), false, false, false
		if c, ok := s.session(ctx, machine, a.to); ok {
			name = conversationName(c, here.Main)
			running, starting, offline = c.Status == proto.StatusWorking, c.Starting, c.Status == proto.StatusOffline
		} else if machine != "" && s.a2aTargetMachineOffline(ctx, a2aRef{Machine: machine, Session: a.to}) {
			offline = true
		}
		text := supervisequeue.RenderRelayQueueTimeout(lang, promptLang, loc, a.to, name, a.excerpt, a.queuedAt, a.waited, running, starting, a.ownerTurn, a.rateLimit, offline, a.pos, a.total, a.attemptWait)
		s.relayOrQueue(ctx, a.from, relayMsg{From: a.to, FromTitle: name, Tool: relaypriority.RelayAlertTool, Text: text, At: now.UTC()})
	}
}
