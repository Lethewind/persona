package assistant

import (
	"cmp"
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/relayfold"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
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
	case supervisequeue.SigReview, sigStarted, sigAgentSendReplies:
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
	return cfg.MainBackground.HoldsTurn() && to != "" && to == cfg.Main && msg.TodoDeliveryID == "" && (msg.Tool != superviseTool || !supervisequeue.HasDeliveryTrackedSignal(msg.Signals)) && supervisequeue.HoldsMainTurn(msg.Tool, msg.State, msg.Card, msg.Urgent || relaypriority.IsUrgent(msg.Priority, false), msg.Quote != nil || msg.Handover != "", msg.Answers != "", msg.Interject, msg.Owner)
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
	atOnce := msg.Owner || strings.HasPrefix(msg.From, approvalResultFrom) // an approval's result goes in as soon as the conversation is idle
	wait, expired := supervisequeue.RelayHoldWith(msg.Due, now, atOnce, turnActive, turn.working, turn.agyStatusUnknown, msg.failedStartWake(), msg.Tool == extensionEventTool, hasSpoke, turn.at, spoke, limits.start, limits.maxTurn, limits.present, msg.decisionWaiting(), msg.decisionSince(), limits.decision,
		msg.Tool == superviseTool, msg.queuedSince(), relaySupervisionMax, msg.Tool == "conversation_send" && relaypriority.RelaySkipsPresence(urgentRelay, msg.Priority), msg.Quote != nil)
	if expired {
		delete(b.ownerTurns, to)
	}
	return wait
}
func (b *relayBook) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}
func (b *relayBook) clearRetryLocked(id string) {
	b.holds.StopLocked(id)
	b.tries.Cleared(id, b.st.Queue.Waiting(id) == 0)
	b.offline.Clear(id)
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
	b.sending.Observe(list, now)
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
	return b.replacingLocked(to) || b.st.Queue.Waiting(to) > 0 || b.holdLocked(to, msg, time.Now(), urgentRelay) > 0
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
	return !s.relayLocked(context.Background()) || slices.ContainsFunc(b.st.Queue.Of(to), func(m relayMsg) bool {
		return m.unresolvedSupervision() || m.Tool == superviseTool && b.tries.InDoubt(relayMsgID(to, m))
	})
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
	a.QueueAlerted, b.QueueAlerted, a.InterruptAttempted, b.InterruptAttempted = false, false, false, false
	return sameRelayValue(a, b)
}

// sameRelayValue compares persisted values, independent of JSON-cloned pointers and time locations or monotonic clocks.
func sameRelayValue(a, b relayMsg) bool {
	normalize := func(m relayMsg) relayMsg {
		supervisequeue.NormalizeTimes((*relayMessage)(&m))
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

// sentRelay is msg, sent to conversation to, on its way out of the queue (relay.Leaving, relay.Shelf).
type sentRelay struct {
	relayStock
	msg        relayMsg
	stopAction string
	again      bool              // what was taken back of it while it was on its way did not arrive: say it again
	ended      bool              // it waited as long as it may
	replay     []superviseSignal // what is to be said again
}

func (r *sentRelay) Same(queued, sent relayMsg) bool { return sameRelayHeadContent(queued, sent) }
func (r *sentRelay) Unchanged(a, b relayMsg) bool    { return sameRelayValue(a, b) }
func (r *sentRelay) SaveSoon()                       { r.s.saveRelayRowsLocked(r.to) }

// Rest: the original send is still live, and the withdrawn head holds only signals it carried.
func (r *sentRelay) Rest(queued, sent relayMsg) bool {
	if sent.Tool != superviseTool || sent.Withdrawn || !queued.Withdrawn || r.ID(queued) != r.ID(sent) {
		return false
	}
	remaining, currentStructured := decodeDigestSignals(queued.Signals)
	delivered, sentStructured := decodeDigestSignals(sent.Signals)
	return currentStructured && sentStructured && !slices.ContainsFunc(remaining, func(g superviseSignal) bool {
		return !slices.ContainsFunc(delivered, func(old superviseSignal) bool { return old.id() == g.id() && old.Key == g.Key })
	})
}

func (r *sentRelay) Settle(st *relayState, rest bool) {
	r.replay = nil
	signals, structured := decodeDigestSignals(r.msg.Signals)
	if r.stopAction != "" && structured && slices.ContainsFunc(signals, isStop) {
		normalizeRelayStateMaps(st)
		recordStops(r.s.legacyBackgroundTold(st).Record().Entries(), r.stopAction, signals, r.to, r.msg, "")
	}
	if rest && structured {
		ackSupervisePendingLocked(st.SupervisePending, signals)
		if len(st.SupervisePending) == 0 {
			st.SupervisePending = nil
		}
	}
	if !r.again || !r.msg.Withdrawn || !structured {
		return
	}
	if st.SupervisePending == nil {
		st.SupervisePending = map[string]superviseSignal{}
	}
	for _, g := range signals {
		if cur, exists := st.SupervisePending[g.id()]; exists {
			g = cur.over(g)
		}
		st.SupervisePending[g.id()] = g
		r.replay = append(r.replay, g)
	}
}

func (r *sentRelay) Left(st *relayState, queue []relayMsg) {
	b := &r.s.relays
	supervisequeue.Left(b.holdsLocked(st), r.to, queue, b.sentByLocked(r.to), r.ended)
}

func (s *Service) sentRelay(id string, msg relayMsg, again, ended bool) *sentRelay {
	return &sentRelay{relayStock: relayStock{relayReceiver: relayReceiver{s: s, to: id}, tool: msg.Tool}, msg: msg, again: again, ended: ended}
}

// delivery is how the queued messages go in.
func (s *Service) delivery() relay.Delivery[relayMsg, *relayState] {
	b := &s.relays
	return relay.NewDelivery[relayMsg, *relayState](&b.mu, relayQueues{s}, &b.tries, &b.sending, b.clock).Every(relayRetryGap).Within(relayRankMaxWait)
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
	var quiet []proto.Session
	waits := s.delivery().Listed(context.Background(), func() (over bool) {
		over, quiet = s.relays.heldLocked().Listed(s.relays.refusals.Over, list, time.Now())
		return over
	})
	for _, c := range quiet {
		go s.reportRelaySetupHeld(context.Background(), machine, machine, c.SessionID, supervisequeue.InputUnconfirmed, nil)
	}
	if !waits {
		return
	}
	ctx := context.Background()
	rows := s.relayRows(ctx, machine, list)
	turns := s.delivery().Round(ctx, func(now time.Time) { s.relays.ownerRoundsSeenLocked(list, now) }, rows)
	for i, turn := range turns {
		if turn.InTurn() {
			s.signalInTurn(ctx, machine, rows[i].To())
		}
	}
	for i, turn := range turns {
		if turn.Closed() {
			s.tellRefusal(machine, rows[i].To())
		} else if turn.Wait() > 0 {
			s.drainAfter(machine, rows[i].To(), turn.Wait())
		}
	}
	for i, turn := range turns {
		if turn.Due() {
			go s.sendPicked(&relaySend{relayRow: rows[i].(relayRow), machine: machine})
		}
	}
}

// relayLine is conversation to's queue as the assistant judges the messages in it (relay.Waiting).
type relayLine struct {
	book         *relayBook
	to           string
	lead, urgent bool // to is a direction's lead; urgent relays are on
	closed       bool // a refusal closed it: only what a person said goes in (safetyrefusal)
}

func (l relayLine) To() string           { return l.to }
func (l relayLine) ID(m relayMsg) string { return relayMsgID(l.to, m) }

// Line: routine messages of one sender wait while an earlier one of it is looked for in the transcript.
func (l relayLine) Line(queue []relayMsg, now time.Time) []relay.Candidate {
	behind := supervisequeue.PendingRelayOrder(len(queue), func(i int) *relayMessage { return (*relayMessage)(&queue[i]) }, now, relayRankMaxWait, relayLookLimit)
	line := make([]relay.Candidate, len(queue))
	for i, m := range queue {
		if line[i] = l.candidate(m, now); !m.Withdrawn && behind(i, relaypriority.RelaySkipsPresence(l.urgent, m.Priority)) {
			line[i] = line[i].Hold(relayLookGap)
		}
	}
	return line
}
func (l relayLine) candidate(m relayMsg, now time.Time) relay.Candidate {
	rank := m.rankInWith(l.lead, l.urgent)
	c := relay.NewCandidate(l.ID(m), rank, m.queuedSince()).
		Hold(l.book.holdLocked(l.to, m, now, l.urgent)).
		Gate(max(l.book.setup.RemainingForRelay(l.to, now, m.holdsSupervisionTurn()), l.book.offline.Remaining(l.to, now))).
		AtOnce(m.Withdrawn).Owner(m.Owner).Awaited(rank <= relayRankDecision).
		Urgent(l.urgent && relaypriority.QueueTier(m.Tool, m.Priority) < 2)
	if !m.Withdrawn {
		c = c.Hold(m.LookAfter.Sub(now))
	}
	if l.closed && !m.fromPerson() {
		c = c.Hold(safetyrefusal.Forever)
	}
	return c
}

// relayRow is a conversation of machine as a list shows it (relay.Row), with what the rest of the assistant says of it: that
// is read before the relay lock is taken.
type relayRow struct {
	relayLine
	s                 *Service
	c                 proto.Session
	placeholder       bool // the active physical segment is not in the node's session list yet
	shut, yieldSwitch bool // shut suppresses a direct send; yieldSwitch marks no non-queue switch blocker
	background        bool // the list used for this try showed background work
	parkedQueue       bool // it is idle and still holds a parked non-relayed runtime queue
}

// relayRows leaves out where something else has to go in first, or that is not the assistant's to write to.
func (s *Service) relayRows(ctx context.Context, machine string, list []proto.Session) (rows []relay.Row[relayMsg]) {
	cfg, leads, pendingIx := s.settings(ctx), s.queueLeads(ctx), s.pendingInteractions()
	for _, c := range list {
		id := c.SessionID
		row := relayRow{relayLine: relayLine{book: &s.relays, to: id, lead: leads[id], urgent: cfg.UrgentRelay}, s: s, c: c,
			placeholder: c.LogicalPlaceholder, background: todoruntime.BackgroundRunning(c), parkedQueue: supervisequeue.IdleParkedRuntimeQueue(c)}
		if !row.placeholder && c.Assistant && c.Cwd == "" && c.Space == "" {
			row.placeholder = s.logicalHistory().IsLogicalOfflineRow(c)
		}
		if s.keptMessages().HasWaiting(id) || s.logicalHistory().DirectionClearInProgress(ctx, machine, id) || s.isShadowedAssistant(cfg, machine, id) {
			continue
		}
		ev := s.logicalHistory().ConversationExecutionViewWith(ctx, machine, id, c, false, pendingIx, false)
		row.shut, row.yieldSwitch = ev.SuppressDirectSend(), !ev.SwitchBlocked()
		row.closed = s.refusalClosesRow(machine, c)
		rows = append(rows, row)
	}
	return rows
}

func (r relayRow) Projected() bool { return r.placeholder }
func (r relayRow) Back() bool {
	return r.c.Status != proto.StatusOffline && r.book.offline.Clear(r.to)
}
func (r relayRow) Working() (turn, beside bool) {
	return r.c.Status == proto.StatusWorking || r.c.Starting, r.background
}

// InTurn: the drain owns the single timer for rate-limited relays.
func (r relayRow) InTurn(queue []relayMsg, now time.Time) (ready bool, due time.Duration) {
	for _, m := range queue {
		ready = ready || m.readyInTurn(now)
		if wait := m.Due.Sub(now); m.Tool == "conversation_send" && wait > 0 && (due == 0 || wait < due) {
			due = wait
		}
	}
	return ready && !r.s.a2aInTurn.Busy(r.to), due
}
func (r relayRow) Open(queue []relayMsg) (time.Duration, bool) {
	if r.shut {
		return 0, false
	}
	return supervisequeue.SwitchYieldWait(r.s.a2aInTurn.Busy(r.to), r.yieldSwitch && r.s.convswitch().HasPendingBatch(r.to), queue, r.book.sentByLocked(r.to), relayRetryGap, r.s.convswitch().Wake)
}
func (r relayRow) Renewed(m relayMsg, now time.Time) relayMsg {
	if !r.parkedQueue {
		supervisequeue.RecheckExpiredReceipt((*relayMessage)(&m), now, relayDeliveryQueuedMaxWait)
	}
	return m
}
func (r relayRow) Closed(wait time.Duration) bool {
	return r.closed && (r.parkedQueue || wait == safetyrefusal.Forever)
}
func (r relayRow) Admit(queue []relayMsg, at int, now time.Time) (int, time.Duration, bool) {
	if r.parkedQueue {
		var wait time.Duration
		if at, wait = supervisequeue.SelectForParkedRuntimeQueue(len(queue), at, now, func(j int) (bool, bool, time.Time) {
			return queue[j].Withdrawn, queue[j].DeliveryQueued, queue[j].LookAfter
		}); at < 0 {
			return at, wait, false
		}
	}
	held := map[string]time.Duration{}
	hold := supervisequeue.HoldForSessionInto(held, r.to, &r.c, queue[at].Tool == superviseTool, queue[at].Continuation, now)
	return at, held[r.to], !hold
}
func (r relayRow) Goes() { r.book.startInflight() }

// relaySend is one message on its way into a conversation. What came of it goes back to the delivery (relay.Outcome), and
// what others keep of that try is told under the relay lock (relay.Hearing).
type relaySend struct {
	relayRow
	machine string

	installed          supervisionHold
	msg, original      relayMsg // as it is sent, and as the queue has it
	over               bool     // it told of a hold that has ended
	receiptOnly        bool     // a pending refusal owns only a receipt: nothing retires or resends it before that write
	err                error
	stale              bool // it is not worth sending any more
	keep               bool // it was not sent, and stays
	landed             bool // an earlier try arrived
	retry              time.Duration
	suppressed         bool // it was not sent because automatic supervision messages are off (supervise_switch.go)
	confirmExhausted   bool // an unconfirmed supervision head hit supervisionConfirmRetryLimit and is retired
	validationDeferred bool // the queue considers its siblings meanwhile
	compactDeferred    bool
	compactTracked     bool

	failure   relayFailure
	refused   bool // for good
	stays     bool // though it was refused
	ended     bool // it waited as long as it may
	deferGone bool
	leaves    bool
	backoff   time.Duration
	on        string // the computer it was for
	then      func(context.Context)
	log       string // the line that says that the computer is away, when that is due
	away      bool   // that is said, or need not be
	sent      *sentRelay
}

// sendPicked sends the message that is marked as being sent and settles it.
func (s *Service) sendPicked(d *relaySend) {
	defer s.relays.endInflight()
	// A transfer must finish before a supervision drain selects its routing state.
	s.supervise.routingMu.RLock()
	defer s.supervise.routingMu.RUnlock()
	head, ok := s.delivery().Head(d.to, func(head relayMsg, queues map[string][]relayMsg) {
		d.over = head.Tool == relayRefusedTool && head.State == supervisequeue.HeldState && !supervisequeue.Holding(s.relays.heldLocked(), head.From, d.to, queues[head.From], s.relays.sentByLocked(head.From))
	})
	if !ok {
		return
	}
	d.msg, d.original, d.receiptOnly = head, head, head.ReviewRefusal != assistantwire.TaskResultPending
	if !s.prepareSupervisionHead(d) {
		s.delivery().GiveUp(d.to, d.Again)
		return
	}
	fenced, unbind := s.writerLease.Bind(context.Background())
	defer unbind()
	if lost := s.deliverPicked(fenced, d); lost && (d.err != nil || d.stale || d.keep) { // the fence ended before it was sent: the queue stays as it was
		s.delivery().GiveUp(d.to, d.Again) // nothing while stopping: the next manager sends it
		return
	}
	s.judgePicked(fenced, d)
	if s.delivery().Stuck(d.to, relayMsgID(d.to, d.msg)) {
		d.then = nil // an earlier try told it or delivered it, and only its removal was not saved
	}
	d.sent = s.sentRelay(d.to, d.msg, !d.landed && !d.refused && !d.suppressed && !d.confirmExhausted, d.ended)
	if d.leaves && d.msg.Tool == superviseTool {
		// A rejected try returns its pre-attempt message. The saved head already
		// includes the speculative timestamp and cannot establish prior doubt.
		d.sent.stopAction = supervisequeue.StopOutcome(d.landed || !d.stale && !d.refused && d.err == nil && !d.keep, d.msg.TriedAt, d.msg.DoubtedAt)
	}
	line := d.relayLine
	line.closed = false // the look after a send only sets a timer: the round it leads to asks whether the gate is closed
	if settled, ok := s.delivery().Settle(d.outcome(), line, d.sent, d.sent, d); ok {
		if settled.Left() && d.sent.stopAction != "" {
			s.reconcileStops(fenced)
		}
		s.tellPicked(d, settled)
	}
}

// outcome is what came of the try, for the queue and for what is remembered of its tries.
func (d *relaySend) outcome() relay.Outcome[relayMsg] {
	o := relay.Tried(d.original, d.msg).After(d.retry)
	if d.landed {
		o = o.Arrived()
	} else if d.err == nil && !d.stale && !d.keep {
		o = o.Accepted()
	}
	if d.leaves {
		if o = o.Leaves(); d.then != nil || d.landed || d.err == nil && !d.stale {
			o = o.Told()
		}
	} else if d.err != nil && !d.keep && d.failure != relayFailedInDoubt {
		o = o.Failed(d.backoff)
		if d.refused {
			o = o.Refused()
		}
		if d.failure == supervisequeue.FailureOriginUnavailable {
			o = o.OriginRefused()
		}
		if d.placeholder {
			o = o.Projected(d.deferGone)
		}
		if roleChangeBusy(d.err) {
			o = o.UntilWorkEnds(d.background) // work this try's own list showed already ends with the next all-idle list
		}
	}
	if d.compactDeferred {
		o = o.Untried()
	}
	if d.validationDeferred {
		o = o.LetOthers()
	}
	if d.msg.ReadFailures > 0 || d.msg.ScanFrom > 0 || d.msg.CancellationCount > 0 {
		o = o.MakesWay()
	}
	return o
}

func (d *relaySend) Took(queue []relayMsg) bool {
	told, changed := supervisequeue.Took(d.book.heldLocked(), d.to, relayMsgID(d.to, d.msg), queue, d.book.sentByLocked(d.to), d.msg.holdsSupervisionTurn())
	if changed {
		d.then = supervisequeue.ChainCtxFunc(d.then, func(ctx context.Context) { d.s.tellRelayResumed(ctx, d.to, told) })
	}
	return changed
}
func (d *relaySend) Paced(now time.Time, wait time.Duration) time.Duration {
	if !supervisequeue.Paced(d.failure) {
		return wait
	}
	failed, notify := d.s.recordFailedLocked(d.machine, d.on, d.to, d.book.sentByLocked(d.to)(d.msg), d.err, now)
	d.then = supervisequeue.ChainCtxFunc(d.then, notify)
	wait, d.log, d.away = failed.Retry(wait)
	return wait
}
func (d *relaySend) Retired(now time.Time) {
	if !d.stale && (d.err == nil || d.landed) && d.msg.Tool == superviseTool && d.msg.Signals != "" {
		d.book.deliveredSupervise.Record(d.to, digestSignalKeys(d.msg.Signals), now)
	}
}
func (d *relaySend) Again(wait time.Duration) { d.s.drainAfterLocked(d.machine, d.to, wait) }

// A drain can beat recovery. Load leases first, then check the head before repair and after a CAS reload.
func (s *Service) prepareSupervisionHead(d *relaySend) bool {
	if !d.msg.holdsSupervisionTurn() {
		return true
	}
	ctx := context.Background()
	b, id := &s.supervise, relayMsgID(d.to, d.msg)
	b.mu.Lock()
	if s.loadSupervisionHoldsLocked(ctx) != nil {
		b.mu.Unlock()
		return false
	}
	d.installed = b.leases().Lookup(d.to, id)
	d.landed = b.retirements.Delivered(d.to, id)
	b.mu.Unlock()
	if d.landed || !supervisequeue.RestoreAcceptance(d.installed.receipt, d.installed.At, (*relayMessage)(&d.msg), s.relays.clock(), relayDeliveryQueuedMaxWait) {
		return true
	}
	if _, known := s.delivery().Amend(ctx, d.to, func(at int, m relayMsg) (_ relayMsg, found, changed bool) {
		found = at == 0 && sameRelayValue(m, d.original)
		return d.msg, found, found
	}); !known {
		return false
	}
	var current bool
	s.superviseOutbox().Read(ctx, func(q map[string][]relayMsg, _ map[string]superviseSignal) {
		current = len(q[d.to]) > 0 && sameRelayValue(q[d.to][0], d.msg)
	})
	d.original = d.msg
	return current
}

// deliverPicked decides whether the message is still to be sent and sends it, without the lock. lost: the writer lease
// ended meanwhile.
func (s *Service) deliverPicked(fenced context.Context, d *relaySend) (lost bool) {
	ctx, cancel := context.WithTimeout(fenced, 90*time.Second)
	defer cancel()
	defer func() { lost = errors.Is(context.Cause(ctx), db.ErrWriterLeaseLost) }()
	machine, id := d.machine, d.to
	if d.landed {
		return lost
	}
	// A needs notice may have been answered on the phone after it queued while the agent's node still
	d.keep = d.receiptOnly
	d.stale = !d.keep && (d.over || d.msg.RetryStopped || d.msg.Withdrawn || s.chatReplyStale(ctx, d.msg))
	if !d.stale && d.msg.Tool == noticeTool && d.msg.Signals != "" {
		// A resolved association retires its notice even when a previous send is in doubt.
		if signals, valid := decodeDigestSignals(d.msg.Signals); valid && len(signals) == 1 && signals[0].DeliveryAssociationPR != "" {
			if task, found, err := s.todo(ctx, signals[0].Todo); err == nil && found {
				d.stale = s.deliveryAssociationResolved(ctx, task, signals[0].DeliveryAssociationPR)
			}
		}
	}
	if !d.stale && d.msg.standalonePermission() {
		// A restored card gets a fresh route. An old wake must leave before its
		_, pending := s.fleet.cards.Woken(d.msg.wake(id), time.Now())
		d.stale = !pending
	}
	if !d.stale && d.msg.Tool == noticeTool && d.msg.State == "needs" {
		// The loading read covers a hub restart whose first drain runs before the todos were read in:
		if t, ok, _ := s.todo(ctx, d.msg.From); ok && t.Quiet {
			if waits, known := s.taskNeedsRecheck(ctx, t); !known {
				d.keep = true
			} else if !waits {
				d.stale = true
			}
		}
	}
	previousLooks, wasDeliveryQueued := d.msg.Looks, d.msg.DeliveryQueued
	if !d.stale && !d.keep && (!d.msg.TriedAt.IsZero() || !d.msg.DoubtedAt.IsZero()) {
		if d.msg.TriedAt.IsZero() {
			d.msg.TriedAt = d.msg.DoubtedAt
		}
		var lookWait time.Duration
		d.landed, lookWait = s.lookForRelay(ctx, machine, id, &d.msg)
		if d.landed {
			return lost
		}
		if now := s.relays.clock(); d.msg.From != id && supervisequeue.CancellationExpired((*relayMessage)(&d.msg), now) {
			r := relay.NewReceiver(&s.relays.mu, relayReceiver{s: s, to: d.msg.From, now: now.UTC()})
			if d.stale = stopUnconfirmedRelay(ctx, s, r, id, d.original); d.stale {
				d.msg = d.original
				d.msg.RetryStopped = true
			}
			d.keep, d.retry = !d.stale, relayWriteBackoff
		} else if exhausted, scanning := supervisequeue.FinishRetry((*relayMessage)(&d.msg), supervisionConfirmRetryLimit, d.installed.receipt); exhausted {
			d.confirmExhausted, d.stale = true, true
		} else if d.msg.DeliveryQueued || d.msg.Looks < relayLookLimit || scanning {
			d.keep, d.retry = true, lookWait
			if !d.placeholder && !d.parkedQueue && supervisequeue.NoteUnreadable((*relayMessage)(&d.msg), approvalResultFrom, d.c, relayLookLimit, now, relayDeliveryQueuedMaxWait) {
				d.then = func(ctx context.Context) { s.approvalUnconfirmed(ctx, machine, id, d.msg, true) }
			}
		}
	}
	// Once a queued delivery ages past relayDeliveryQueuedMaxWait, recheck supervision staleness immediately
	if !d.stale && d.keep && wasDeliveryQueued && !d.msg.DeliveryQueued && d.msg.Tool == superviseTool {
		checked, digestStale, digestKeep, _ := s.recheckQueuedDigestDetailed(ctx, id, d.original)
		if digestStale {
			d.stale, d.keep, d.retry = true, false, 0
		} else if !digestKeep {
			updated := checked
			updated.TriedAt, updated.Looks, updated.LookAfter, updated.DeliveryQueued = d.msg.TriedAt, d.msg.Looks, d.msg.LookAfter, d.msg.DeliveryQueued
			d.original, d.msg = checked, updated
		}
	}
	if !d.stale && !d.keep && d.msg.Tool == superviseTool {
		var checked relayMsg
		var triedMismatch bool
		checked, d.stale, d.keep, triedMismatch = s.recheckQueuedDigestDetailed(ctx, id, d.original)
		d.validationDeferred = d.keep && !triedMismatch
		if !d.stale && !d.keep {
			d.original, d.msg = checked, checked
		} else if triedMismatch {
			if supervisequeue.ChangedDigestExhausted((*relayMessage)(&d.msg), previousLooks, relayLookLimit, supervisionConfirmRetryLimit) {
				d.confirmExhausted, d.stale, d.keep = true, true, false
			} else {
				d.retry = relayLookGap
			}
		}
	}
	if !d.stale && !d.keep && d.msg.Tool == prFollowupTool {
		// Pre-upgrade queued follow-ups also become quiet. A delivery
		quiet := d.msg
		quiet.OnceID = relayMsgID(id, d.original)
		_, d.stale = s.keepRelayLater(id, quiet)
		if d.keep = !d.stale; d.keep {
			d.retry = relayRetryGap
		}
	}
	if !d.stale && !d.keep && !mainBackgroundHoldApplies(s.settings(ctx), id, d.msg) {
		if wait, hold, tracked := s.maybeCompactMainBeforeRelay(ctx, machine, id, d.msg, true); hold {
			d.keep, d.retry, d.compactDeferred, d.compactTracked = true, wait, true, tracked
		}
	}
	if !d.stale && !d.keep && (d.parkedQueue || s.targetIdleParkedRuntimeQueue(machine, id)) {
		// Target still has a parked non-relayed runtime queue while idle: keep the head queued
		// without re-sending into the parked queue until the session's queue moves or clears.
		d.keep = true
	}
	if !d.stale && !d.keep {
		d.msg, d.retry, d.err = s.tryQueuedApprovalRelay(ctx, machine, id, &d.original)
		d.keep = d.retry > 0
		if relaySuppressed(d.err) { // restored after a restart or a reconnect, or left by a withdrawal that did not reach it
			d.stale, d.suppressed, d.keep, d.retry, d.err = true, true, false, 0, nil // leaves unsent: nothing replayed, nobody pushed
		} else if errors.Is(d.err, errSupervisionConfirmExhausted) || errors.Is(d.err, approvaldurable.ErrResultUnconfirmed) {
			d.confirmExhausted = true
			d.stale, d.keep, d.retry, d.err = true, false, 0, nil
		} else if errors.Is(d.err, errStandalonePermissionStale) {
			d.stale, d.err = true, nil
		} else if errors.Is(d.err, safetyrefusal.ErrWaits) {
			d.keep, d.compactDeferred, d.err = true, true, nil // another message took the one turn: it waits as before
		}
	}
	return lost
}

// judgePicked is what the outcome says, still without the lock: whether the message leaves its queue, how long it waits
// otherwise, and who is told once that is settled.
func (s *Service) judgePicked(ctx context.Context, d *relaySend) {
	machine, id := d.machine, d.to
	// Withdrawing the text does not erase an earlier send's outcome. If its in-doubt line has since landed, the
	if !d.landed && !d.receiptOnly && d.msg.Withdrawn {
		d.landed, d.retry = s.checkWithdrawn(ctx, machine, id, &d.msg)
		if d.retry > 0 {
			d.stale, d.keep = false, true
		}
	}
	// What the failure says (relayFailureOf): refused for good, it leaves the queue once unless its kind keeps it
	if d.stale && d.msg.RetryStopped {
		d.then = func(ctx context.Context) {
			s.drainIfIdle(ctx, s.directionMachine(ctx, s.settings(ctx), d.msg.From), d.msg.From)
		}
	} else if d.receiptOnly {
		if s.saveReviewRefusal(context.Background(), id, d.msg, d.msg.ReviewRefusal) {
			d.stale, d.keep, d.refused = true, false, true
			if !d.msg.Withdrawn {
				d.then = func(ctx context.Context) {
					s.reportRelayRefused(ctx, machine, id, superviseTool, proto.CodeOrchestratorOverrideUnsupported)
				}
			}
		} else {
			d.retry = relayWriteBackoff
		}
	} else if d.confirmExhausted && strings.HasPrefix(d.msg.From, approvalResultFrom) {
		s.logf("relay to %s: message %s: %v; it leaves the queue and the owner is told", short(id), relayMsgID(id, d.msg), approvaldurable.ErrResultUnconfirmed)
		d.then = func(ctx context.Context) { s.approvalUnconfirmed(ctx, machine, id, d.msg, false) }
	} else if d.confirmExhausted {
		s.logf("relay to %s: supervision send unconfirmed after %d confirmation cycle(s); retiring stuck queue head", short(id), d.msg.ConfirmFails)
		d.then = func(ctx context.Context) {
			s.markRelayTaskResultOutcome(ctx, d.msg, assistantwire.TaskResultUnconfirmed)
			s.reportSupervisionUnconfirmed(ctx, machine, id)
		}
	}
	d.on = machine
	if d.err != nil && !d.keep {
		d.failure = relayFailureOf(d.err)
		d.msg.InterruptAttempted = d.msg.InterruptAttempted || supervisequeue.IsSteerTimeout(d.err) // persist for dequeue retry (#33624 R2-Q6)
		if d.failure == relayFailedRefused {
			d.refused = true
			d.stays, d.then = s.relayRefused(machine, id, &d.msg, d.err)
		} else if d.failure != relayFailedInDoubt && d.failure != relayFailedGone {
			d.on = s.logicalExecutionMachine(context.Background(), machine, id)
			_, final := supervisequeue.PermanentRPCError(d.err)
			var end string
			var delay time.Duration
			s.delivery().Refused(id, relayMsgID(id, d.msg), final, func(finals int, mended bool, previous time.Duration, now time.Time) {
				end, delay = s.relays.heldLocked().Next(finals, mended, id, d.err, d.failure, relayPermanentMaxRetries, d.msg.queuedSince(), relayRetryGap, previous, now)
			})
			if d.ended = end == supervisequeue.CodeExpired; end != "" {
				s.logf("relay to %s: not taken for good (%s): %v", short(id), end, d.err)
				d.stays, d.then = s.relayRefused(machine, id, &d.msg, supervisequeue.EndRefusal(end, d.err))
				d.refused = !d.ended || !d.stays // what can't leave goes on at the same pace
			}
			if !d.refused {
				d.backoff, d.retry = delay, max(d.retry, delay)
			}
		}
		if d.stays && d.msg.ReviewRefusal != assistantwire.TaskResultPending {
			d.retry = relayWriteBackoff
		}
		d.deferGone = d.failure == relayFailedGone && d.placeholder && s.delivery().Gone(relayMsgID(id, d.msg), relayPlaceholderGoneRetries)
	}
	d.leaves = d.stale || d.refused && !d.stays || !d.keep && (d.err == nil || (d.failure == relayFailedGone && !d.deferGone))
	// A deterministic session_not_found is classified Refused (not Gone), so the
	cardSessionMissing := d.leaves && d.err != nil && d.msg.Card != "" && supervisequeue.CardSessionMissing(d.err)
	if d.leaves && d.err != nil && (d.failure == relayFailedGone || cardSessionMissing) {
		s.dropGone(d)
	}
}

// dropGone hands on what a message carried whose receiver is gone.
func (s *Service) dropGone(d *relaySend) {
	machine, id, msg := d.machine, d.to, d.msg
	drainAt := func(ctx context.Context, machine, to string) {
		s.publish(ctx)
		if c, ok := s.session(ctx, machine, to); ok && c.Status != proto.StatusWorking && !c.Starting {
			s.drainRelays(machine, []proto.Session{c})
		}
	}
	// Dropped: a hand-over it carried will not be tried again, marked before the queue without it is saved.
	s.handovers.Ended(msg.Handover, relayfold.HandoverGone)
	switch {
	case msg.Tool == "conversation_send" || msg.Tool == "conversation_new":
		d.then = func(ctx context.Context) {
			s.tellRelayRefused(ctx, machine, id, msg, prompts.RelayRefused{Code: relayfold.HandoverGone})
		}
	case msg.Tool == superviseTool:
		d.then = func(ctx context.Context) { s.markRelayTaskResultOutcome(ctx, msg, assistantwire.TaskResultUnconfirmed) }
	case msg.Tool == askAnswerTool && !supervisequeue.IsApprovalAnswer((*relayMessage)(&msg), approvalResultFrom):
		// Preserve an owner's card answer when a side conversation is gone by moving it to the main conversation,
		here := s.settings(context.Background())
		if here.Main != "" && here.Main != id && s.moveRelay(here.Main, msg) {
			mainMachine := here.mainRouteMachine()
			d.then = func(ctx context.Context) { drainAt(ctx, mainMachine, here.Main) }
		}
	case msg.Card != "":
		// A routed internal card whose reviewer vanished: atomically re-resolve CURRENT ownership (lead1 if
		if fb := s.fallbackGoneCardReviewerCurrentOutcome(context.Background(), machine, id, msg); fb.committed {
			dst, dstMachine := fb.dst, fb.machine
			d.then = func(ctx context.Context) { drainAt(ctx, dstMachine, dst) }
		} else if fb.retryable {
			// The replacement's durable commit failed: keep the old head (leaves=false) so it is retried and
			// the old queue is not emptied. The fallback already rolled route/queue back.
			d.leaves = false
		}
	}
}

// tellPicked tells everybody who is to hear of a settled send, without the lock, and drains what waited behind it.
func (s *Service) tellPicked(d *relaySend, settled relay.Settled) {
	taken, headGone := settled.Left(), settled.Left() || d.stale && settled.Absent()
	machine, id, msg := d.machine, d.to, d.msg
	if taken {
		s.logf("relay to %s: queue head retired and saved", short(id))
	} else if settled.Moved() {
		s.logf("relay to %s: head changed before retirement was saved; reselecting after %s", short(id), relayWriteBackoff)
	}
	if d.compactTracked && !s.mainAutoCompactInFlight(machine, id) {
		s.drainAfter(machine, id, 0)
	}
	if taken && len(d.sent.replay) > 0 { // a head that did not leave still holds these signals
		s.restoreDigest(d.sent.replay, time.Time{}, time.Time{})
	}
	if taken && !d.stale && d.err == nil {
		s.availability().AvailQueueDelivered(machine, id, relayKind(msg), msg.QueuedAt, msg.Depth, time.Now())
	}
	if headGone && !d.landed && (d.stale || d.confirmExhausted || d.refused || (d.err != nil && d.failure == relayFailedGone)) && msg.holdsSupervisionTurn() {
		s.dropPendingSupervisionHold(context.Background(), id, supervisionHoldLease{d.installed.At, relayMsgID(id, msg)})
	}
	if headGone && msg.Tool == superviseTool {
		s.forgetSupervisionHead(id, relayMsgID(id, msg))
	}
	if headGone {
		s.publish(context.Background()) // it no longer shows waiting
	}
	if (d.confirmExhausted || d.stale && msg.Tool == superviseTool) && headGone {
		s.schedulePendingSupervision() // unblock supervision signals that waited behind the retired head
	}
	if d.suppressed {
		s.logf("relay to %s: supervision message suppressed, automatic supervision messages are off", short(id))
	}
	if d.then != nil && (!d.keep || !settled.Absent()) { // what was kept may have been taken out meanwhile: then it is no longer waiting
		d.then(context.Background())
	}
	// One that could not leave is looked at again when Settle has it, not at once (#44214).
	if (taken || settled.Absent()) && (d.stale || d.refused && !d.stays) || (taken && d.err == nil && settled.More() && settled.TurnEnded()) {
		if list, err := s.sessions(context.Background(), machine); err == nil {
			s.drainRelays(machine, list) // a message queued behind the stale, refused, or already-finished turn is due as well
		}
	} else if !d.keep && d.err != nil && !d.refused { // relayRefused logged a refusal
		if settled.LookAgain() {
			s.origins().ReconcileInbox(s.runCtx(), machine, id)
		}
		if line := supervisequeue.RelayFailureLog(short(id), d.err, d.away, d.log, d.backoff, relayRetryGap); line != "" {
			s.logf("%s", line)
		}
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

// heldLocked is holdsLocked of the state in memory.
func (b *relayBook) heldLocked() *supervisequeue.HeldQueues { return b.holdsLocked(&b.st) }
func (b *relayBook) holdsLocked(st *relayState) *supervisequeue.HeldQueues {
	return supervisequeue.NewHeldQueues(&b.setup, &b.offline, &st.SetupNotified)
}
func (b *relayBook) sentByLocked(to string) func(relayMsg) supervisequeue.Sender {
	return func(m relayMsg) supervisequeue.Sender {
		return supervisequeue.SenderOf(relayMsgID(to, m), (*relayMessage)(&m), b.tries.InDoubt(relayMsgID(to, m)))
	}
}

// recordFailedLocked paces the messages that wait for conversation id, which runs on computer on and did not take message
// tried (none: any of them). notify tells who is to hear of it now, except those that were answered.
func (s *Service) recordFailedLocked(machine, on, id string, tried supervisequeue.Sender, err error, now time.Time, answered ...string) (failed supervisequeue.Failed[relayMsg], notify func(context.Context)) {
	b := &s.relays
	loaded := s.relayLocked(context.Background())
	failed = supervisequeue.RecordFailed(b.holdsLocked(&b.st), short(id), id, machine, on, tried, err, maps.Collect(b.st.Queue.Each()), b.sentByLocked(id), relayRetryGap, now)
	if !loaded || !failed.Changed() {
		return failed, nil
	}
	s.saveRelayBestEffortLocked()
	return failed, func(ctx context.Context) {
		b.startInflight() // a stop waits for the notices: who counts as told is told
		go func() {
			defer b.endInflight()
			failed.Tell(answered, func(code, on string) { s.reportRelaySetupHeld(ctx, machine, on, id, code, err) },
				func(msg relayMsg, about prompts.RelayRefused) { s.tellRelayRefused(ctx, machine, id, msg, about) })
		}()
	}
}
func (s *Service) scheduleQueuedRetry(machine, id string, err error, answered ...string) {
	if machine == "" || id == "" || err == nil || errors.Is(err, safetyrefusal.ErrWaits) {
		return
	}
	if supervisequeue.Paced(relayFailureOf(err)) {
		b, on := &s.relays, s.logicalExecutionMachine(context.Background(), machine, id)
		b.mu.Lock()
		now := b.clock()
		failed, notify := s.recordFailedLocked(machine, on, id, supervisequeue.Sender{}, err, now, answered...)
		b.tries.ReceiverMissed(id, now)
		if wait, _, _ := failed.Retry(relayRetryGap); wait > 0 {
			s.drainAfterLocked(machine, id, wait)
		}
		b.mu.Unlock()
		if notify != nil {
			notify(context.Background())
		}
		return
	}
	if relayRetryGap > 0 {
		s.drainAfter(machine, id, relayRetryGap)
	}
}
func (s *Service) resumeSetupRelays(ctx context.Context, machine, sid string) {
	r := &relayResume{s: s, machine: machine, wake: map[string]string{}}
	s.delivery().Resume(ctx, sid, r)
	for id, on := range r.wake {
		if m := cmp.Or(on, s.conversationMachine(ctx, id, ""), s.settings(ctx).MachineID); m != "" {
			s.drainAfter(m, id, 0)
		}
	}
}

// relayResume is a setup, launcher or model that changed: on machine, or on any computer ("").
type relayResume struct {
	s       *Service
	machine string
	on      map[string]string // conversation → its computer
	wake    map[string]string // those with messages to deliver now → their computer, "" unknown
}

func (r *relayResume) Any() bool { return r.s.relays.setup.Len() > 0 }
func (r *relayResume) Release(sid string) ([]string, bool) {
	convs, machines, changed := r.s.relays.heldLocked().Resume(sid, r.machine, r.s.sameMachine)
	r.on = map[string]string{}
	for i, id := range convs {
		r.on[id] = machines[i]
	}
	return convs, changed
}
func (r *relayResume) Due(id string, m relayMsg) (relayMsg, bool) {
	deferred := r.s.relays.sentByLocked(id)(m).Deferred()
	m.LookAfter = time.Time{}
	return m, deferred
}
func (r *relayResume) Ended(id string, waits bool) {
	if r.s.relays.clearRetryLocked(id); waits {
		r.wake[id] = r.on[id]
	}
}
func (s *Service) hasNonPreemptibleQueuedRelay(id string) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sending.Sending(id) {
		return true
	}
	if !s.relayLocked(context.Background()) {
		return false
	}
	for _, msg := range b.st.Queue.Of(id) {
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

// relaySweep is the look of the regular check at every queue (relay.Sweeping).
type relaySweep struct {
	s      *Service
	now    time.Time
	urgent bool
	leads  map[string]bool
}

func (w relaySweep) Waiting(to string) relay.Waiting[relayMsg] {
	return relayLine{book: &w.s.relays, to: to, lead: w.leads[to], urgent: w.urgent}
}

// Stays: a queue that is reserved is mid-migration and not looked at: its route does not match its owner yet.
func (w relaySweep) Stays(to string, m relayMsg) (string, bool) {
	if !m.standalonePermission() {
		return "", true
	}
	if _, pending := w.s.fleet.cards.Woken(m.wake(to), w.now); pending {
		return "", true
	}
	// Not bound to this queue: if the SAME occurrence is live on another rung, migrate the unique wake there
	if cur, _, live := w.s.fleet.cards.LiveRung(m.wake(to), w.now); live && cur != to {
		return cur, false
	}
	return "", false
}

// Overdue: a live timer may still reflect a working owner's safety deadline after its turn ended and the
func (w relaySweep) Overdue(to string) bool { return w.s.relays.ownerTurns[to].working }
func (w relaySweep) Swept(queues map[string][]relayMsg) {
	b := &w.s.relays
	maps.DeleteFunc(b.st.Spoke, func(id string, spoke time.Time) bool {
		return len(queues[id]) == 0 && w.now.Sub(spoke) >= b.timings().present
	})
}

// drainHeldRelays recovers queues whose timers were lost on restart, missed a session-list edge, or could not read
func (s *Service) drainHeldRelays(ctx context.Context, now time.Time) {
	s.escalateStaleSupervisorRelays(ctx, now)
	s.recheckSetupBlockedSupervision(ctx)
	here := s.settings(ctx)
	leads := s.queueLeads(ctx)
	b := &s.relays
	limits := b.timings()
	due, pruned, ok := s.delivery().Sweep(ctx, now, relaySweep{s, now, here.UrgentRelay, leads})
	if !ok {
		return
	}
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
		pos, total                     int
		queuedAt                       time.Time
		waited                         time.Duration
		ownerTurn, rateLimit           bool
	}
	b := &s.relays
	var alerts []alertItem
	if !s.delivery().Mark(ctx, func(to string, m relayMsg, at, of int) (relayMsg, bool) {
		if !relaypriority.RelayAlertDue(m.Tool, m.From, to, m.NoWake, m.Withdrawn, m.QueueAlerted, m.queuedSince(), now, threshold) {
			return m, false
		}
		m.QueueAlerted = true
		queued, limited := m.queuedSince().Round(0), m.Due.Round(0).After(now)
		alerts = append(alerts, alertItem{to: to, from: m.From, excerpt: clip(oneLine(m.Text), 120), attemptWait: m.attemptWaitKey(), pos: at + 1, total: of, queuedAt: queued, waited: now.Sub(queued),
			ownerTurn: !limited && b.holdLocked(to, m, now, here.UrgentRelay) > 0, rateLimit: limited})
		return m, true
	}) {
		return
	}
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

// relayHandoverMarks are, of the relay queue, when the replies queued for conversation asker that name a hand-over were
// made, by hand-over, and the hand-overs whose message is queued for conversation replier after a try that may have
// gone in (in doubt).
func (s *Service) relayHandoverMarks(asker, replier string) (answered map[string][]time.Time, inDoubt map[string]bool) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	answered, inDoubt = map[string][]time.Time{}, map[string]bool{}
	if !s.relayLocked(context.Background()) {
		return answered, inDoubt
	}
	for _, m := range b.st.Queue.Of(asker) {
		if m.Answers != "" {
			answered[m.Answers] = append(answered[m.Answers], m.At)
		}
	}
	for _, m := range b.st.Queue.Of(replier) {
		if m.Handover != "" && !m.TriedAt.IsZero() {
			inDoubt[m.Handover] = true
		}
	}
	return answered, inDoubt
}

// queueLeads are the conversations that are a direction's lead (isLeader), for a drain to rank a hand-over in a lead's
// queue ahead of the rest (relayMsg.rankIn). They are read before the relay lock is taken, and only while a queue holds a
// hand-over, the one message whose rank they change: nil otherwise. One queued meanwhile ranks with the rest until the
// next drain.
func (s *Service) queueLeads(ctx context.Context) map[string]bool {
	b := &s.relays
	b.mu.Lock()
	held := false
	if s.relayLocked(ctx) {
		for _, q := range b.st.Queue.Each() {
			if slices.ContainsFunc(q, func(m relayMsg) bool { return m.Handover != "" }) {
				held = true
				break
			}
		}
	}
	b.mu.Unlock()
	if !held {
		return nil
	}
	out := map[string]bool{}
	for _, id := range s.supervisors(ctx).ActiveIDs(ctx) {
		if s.supervisionRoleOf(ctx, id).IsLeader() {
			out[id] = true
		}
	}
	return out
}
