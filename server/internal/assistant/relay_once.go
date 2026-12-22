package assistant

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/relayfold"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Every try carries the same once_id. The node caches the receipt until expiry or restart.
// The queue also saves the start of a try before sending and checks the transcript when the outcome is in doubt.
// A line can appear late even after a successful read, so both a miss and a read error get another look.
const (
	relayCheckWait = 15 * time.Second
	relayLookGap   = 10 * time.Second
	relayLookLimit = 3
)

// relayDeliveryQueuedMaxWait bounds how long a relay accepted with queued:true waits for its transcript item
// before releasing DeliveryQueued back to staleness recheck and bounded confirmation/retirement.
var relayDeliveryQueuedMaxWait = 10 * time.Minute

// supervisionConfirmRetryLimit bounds how many transcript-confirmation failure cycles an unconfirmed supervision
// relay undergoes before retiring the stuck queue head so newer supervision can deliver. The notice goes to another
// conversation (reportSupervisionUnconfirmed); it is not an owner push.
var supervisionConfirmRetryLimit = 3

// supervisionConfirmDelays bounds brief post-send settle re-checks for a successful supervision RPC whose
// runtime flushes transcript items asynchronously or coalesced a concurrent pre-send snapshot.
var supervisionConfirmDelays = []time.Duration{
	150 * time.Millisecond,
	350 * time.Millisecond,
	500 * time.Millisecond,
}

// relayMsgID is the once_id every try of message msg to conversation to goes under: made from the message, so
// the same after the manager restarts and for messages queued before ids existed, and different for any other one.
// A detached continuation's text may change when its grant is consumed; its occurrence metadata, not that text,
// identifies the delivery. relayLocked pins the old text hash on pre-upgrade queued continuations. The pure identity
// rules live in relayfold (#34788, Lane C2); this is the root projection and forwarder.
func relayMsgID(to string, msg relayMsg) string {
	return relayfold.MessageID(to, relayIdentity(msg))
}

// legacyRelayMsgID is the identity used before continuation text became
// non-identifying. It is retained only when loading an existing queue.
func legacyRelayMsgID(to string, msg relayMsg) string {
	return relayfold.LegacyMessageID(to, relayIdentity(msg))
}

// sameLegacyContinuationRelay recognizes the journal occurrence of a queued
// pre-upgrade continuation even after its retry text becomes a no-retry notice.
// Its pinned OnceID deliberately remains the old text hash, so comparing only
// the newly computed ID would append the same journal result again.
func sameLegacyContinuationRelay(a, b relayMsg) bool {
	return relayfold.SameLegacyContinuation(relayIdentity(a), relayIdentity(b))
}

// relayIdentity projects the identity-relevant fields of a root relay message
// for the relayfold identity rules.
func relayIdentity(msg relayMsg) relayfold.Identity {
	return relayfold.NewIdentity(msg.OnceID, msg.From, msg.Tool, msg.State, msg.At, msg.Text,
		msg.Continuation, msg.ContinuationDigest)
}

func relayMsgIDText(to string, msg relayMsg, text string) string {
	return relayfold.MessageIDText(to, msg.From, msg.Tool, msg.State, msg.At, text)
}

func relayInDoubt(err error) bool { return supervisequeue.RelayInDoubt(err) }

const relayClockSlack = 30 * time.Second

func relayWords(s string) string { return agentdelivery.RelayWords(s) }

// relayArrived scans backward for the relay's text and source since the first try that may have gone in.
// It bypasses the manager's database history cache on the active source so freshly written turns are visible before
// debounced session revision updates arrive. An incomplete scan returns an error. A miss can still be a late write.
func (s *Service) relayArrived(machine, to string, msg relayMsg) (bool, error) {
	text := strings.TrimSpace(relayDeliveryText(msg, s.quoteWords(context.Background(), msg.Quote)))
	want := relayWords(text)
	approvalResult := msg.Tool == askAnswerTool && strings.HasPrefix(msg.From, approvalResultFrom)
	if approvalResult {
		want = relayWords(msg.Text)
	}
	ctx, cancel := context.WithTimeout(withLiveHistoryRead(context.Background()), relayCheckWait)
	defer cancel()
	return agentdelivery.ConfirmRelayTranscript(ctx, relayMsgID(to, msg), msg.From, text, want, msg.TodoDeliveryID,
		supervisequeue.TranscriptCutoffSince(msg.TriedAt, msg.DoubtedAt), relayClockSlack, approvalResult,
		msg.Tool == "conversation_send" || msg.Tool == "conversation_new", 10,
		func(ctx context.Context, _, beforeSeq int) ([]proto.Item, bool, error) {
			var page historyPage
			err := s.call(ctx, machine, DeviceSessionItems, agentdelivery.RelayTranscriptPageParams(to, beforeSeq), &page)
			return page.Items, page.HasMore != nil && *page.HasMore, err
		})
}

// errSupervisionRelayUnconfirmed marks a supervision send whose RPC returned without a matching user item in the
// destination transcript. It is not a refusal; the caller persists the relay with its attempt state for reconciliation.
var errSupervisionRelayUnconfirmed = errors.New("supervision send not confirmed in transcript")

var errRelayQueued = errors.New("the receiving conversation queued the message")

func (msg relayMsg) attemptWaitKey() string {
	if msg.DeliveryQueued {
		return "assistant-conversations.relay_wait_receiver_queued"
	}
	if !msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero() {
		return "assistant-conversations.relay_wait_confirming"
	}
	return ""
}

// errSupervisionConfirmExhausted marks a queued supervision relay that exhausted supervisionConfirmRetryLimit
// transcript-confirmation cycles without matching in the destination transcript.
var errSupervisionConfirmExhausted = errors.New("supervision send unconfirmed after retry limit")

func (s *Service) targetIdleParkedRuntimeQueue(machine, to string) bool {
	if machine == "" || to == "" {
		return false
	}
	c, ok := s.session(context.Background(), machine, to)
	return ok && supervisequeue.IdleParkedRuntimeQueue(c)
}

// A delayed queue receipt cannot retire an owner turn that started after this attempt.
func (s *Service) releaseStaleQueuedOwnerTurn(machine, to string, tried time.Time) {
	if machine == "" || to == "" || tried.IsZero() {
		return
	}
	c, ok := s.session(context.Background(), machine, to)
	if !ok || c.Starting || (c.Status != proto.StatusIdle && c.Status != proto.StatusDone) {
		return
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if turn, ok := b.ownerTurns[to]; ok && turn.at.Before(tried) &&
		(supervisequeue.IdleParkedRuntimeQueue(c) || !turn.working && tried.Sub(turn.at) > b.timings().start) {
		delete(b.ownerTurns, to)
	}
}

// lookForRelay notes a match as delivered. Otherwise it advances the relay's look schedule and returns the wait
// before the next transcript check.
func (s *Service) lookForRelay(machine, to string, msg *relayMsg) (bool, time.Duration) {
	landed, err := s.relayArrived(machine, to, *msg)
	if landed && s.confirmTodoRelay(context.Background(), *msg) {
		s.logf("relay to %s: transcript confirmed a try in doubt; queue retirement pending", short(to))
		s.relayDelivered(context.Background(), to, *msg)
		return true, 0
	}
	if err != nil {
		s.logf("relay to %s: transcript check failed: %v", short(to), err)
	}
	return false, s.advanceRelayLookFor(machine, to, msg)
}

func (s *Service) advanceRelayLook(to string, msg *relayMsg) time.Duration {
	return s.advanceRelayLookFor("", to, msg)
}

func (s *Service) advanceRelayLookFor(machine, to string, msg *relayMsg) time.Duration {
	now := s.relays.clock().UTC()
	if msg.DeliveryQueued && supervisequeue.DeliveryQueuedExpired(
		supervisequeue.DeliveryQueuedSince(msg.TriedAt, msg.DoubtedAt, msg.QueuedAt, msg.At), now, relayDeliveryQueuedMaxWait) &&
		s.targetIdleParkedRuntimeQueue(machine, to) {
		wait := supervisequeue.ParkedDeliveryQueuedRecheckWait(relayLookGap, relayDeliveryQueuedMaxWait)
		msg.LookAfter = now.Add(wait)
		return wait
	}
	wait, elapsed, released := supervisequeue.AdvanceRelayLook(&msg.DeliveryQueued, &msg.Looks, &msg.LookAfter,
		msg.TriedAt, msg.DoubtedAt, msg.QueuedAt, msg.At, now, relayLookGap, relayDeliveryQueuedMaxWait, relayLookLimit)
	if released {
		s.logf("relay to %s: queued delivery unconfirmed after %s; releasing queued wait", short(to), elapsed.Truncate(time.Second))
	}
	return wait
}

// confirmSupervisionRelay checks the destination transcript after a supervision send, including a successful RPC
// return (#12567). Only a durable queue can take over delivery without a transcript item (#33163).
func (s *Service) confirmSupervisionRelay(ctx context.Context, machine, to string, msg *relayMsg, res superviseRoundReply, round, inDoubt bool) (bool, time.Duration) {
	if supervisequeue.QueuedReceiptCompletesSupervision(msg.Tool == superviseTool, res.Queued, res.QueuedDurable, inDoubt) {
		if s.confirmTodoRelay(ctx, *msg) {
			s.deferSupervisionHoldLease(to, res.holdLease, true)
			s.relayDelivered(ctx, to, *msg)
			s.forgetDoubt(to, *msg)
			return true, 0
		}
		msg.DeliveryQueued = true
		return false, s.advanceRelayLookFor(machine, to, msg)
	}
	check := func() (bool, error) {
		landed, err := s.relayArrived(machine, to, *msg)
		if !landed && err == nil && res.SessionID != "" && res.SessionID != to {
			landed, err = s.relayArrived(machine, res.SessionID, *msg)
		}
		return landed, err
	}
	var delays []time.Duration
	if !inDoubt && !res.Queued && !msg.DeliveryQueued {
		delays = supervisionConfirmDelays
	}
	landed, err := supervisequeue.CheckTranscript(ctx, delays, check)
	if landed && s.confirmTodoRelay(ctx, *msg) {
		if inDoubt {
			s.logf("relay to %s: transcript confirmed a try in doubt; queue retirement pending", short(to))
		}
		if !inDoubt && round {
			s.superviseRoundAnswered(to, res)
		}
		s.relayDelivered(ctx, to, *msg)
		return true, 0
	}
	if err != nil {
		s.logf("relay to %s: transcript check failed: %v", short(to), err)
	}
	msg.DeliveryQueued = res.Queued || msg.DeliveryQueued
	return false, s.advanceRelayLookFor(machine, to, msg)
}

func (s *Service) noteDoubt(to string, msg relayMsg, tried time.Time) {
	b := &s.relays
	b.mu.Lock()
	if b.doubted == nil {
		b.doubted = map[string]time.Time{}
	}
	id := relayMsgID(to, msg)
	if _, ok := b.doubted[id]; !ok {
		b.doubted[id] = tried
	}
	b.mu.Unlock()
}

func (s *Service) recordQueuedDoubt(to string, msg *relayMsg) {
	b := &s.relays
	b.mu.Lock()
	if b.doubted == nil {
		b.doubted = map[string]time.Time{}
	}
	id := relayMsgID(to, *msg)
	triedAt, ok := b.doubted[id]
	if !ok {
		triedAt = cmp.Or(msg.DoubtedAt, msg.TriedAt)
		b.doubted[id] = triedAt
	}
	if msg.holdsSupervisionTurn() {
		msg.DoubtedAt = triedAt
		// Keep the doubt with the durable queue head too. A restart loses b.doubted, and a confirmation may rewrite
		// the head's signals while this send is in flight; neither may turn a late-visible original into a replay (#5732).
		q := b.st.Queue[to]
		for i := range q {
			if relayMsgID(to, q[i]) != id {
				continue
			}
			if q[i].DoubtedAt.IsZero() {
				q[i].DoubtedAt = triedAt
			}
			q[i].Looks, q[i].LookAfter, q[i].ConfirmFails = msg.Looks, msg.LookAfter, msg.ConfirmFails
			q[i].DeliveryQueued = msg.DeliveryQueued
			b.st.Queue[to] = q
			s.saveRelayBestEffortLocked()
			break
		}
	}
	b.mu.Unlock()
}

// tryDirectRelay carries an immediate try's start into the queue if the send ends in doubt.
func (s *Service) tryDirectRelay(ctx context.Context, machine, to string, msg *relayMsg) error {
	_, err := s.tryDirectRelayWithHold(ctx, machine, to, msg)
	return err
}

func (s *Service) tryDirectRelayWithHold(ctx context.Context, machine, to string, msg *relayMsg) (kept bool, err error) {
	if held, err := s.holdMainBackground(ctx, to, *msg); held {
		return err == nil, err
	}
	if _, hold, _ := s.maybeCompactMainBeforeRelay(ctx, machine, to, *msg, false); hold {
		return false, &rpc.Error{Code: assistantwire.CodeConversationCompacting, Message: i18n.T(s.lang(ctx), "assistant-start.compacting")}
	}
	tried := s.relays.clock().UTC()
	if msg.Tool == superviseTool && msg.OnceID == "" {
		msg.OnceID = relayMsgID(to, *msg)
	}
	res, round, err := s.sendRelay(ctx, machine, to, *msg)
	if msg.Tool != superviseTool {
		switch {
		case err == nil && !res.Queued:
			s.relayDelivered(ctx, to, *msg)
		case err == nil:
			msg.TriedAt, msg.DoubtedAt, msg.DeliveryQueued = tried, tried, true
			msg.LookAfter = s.relays.clock().Add(relayLookGap)
			err = errRelayQueued
			s.deferSupervisionHoldLease(to, res.holdLease, true)
			s.releaseStaleQueuedOwnerTurn(machine, to, msg.TriedAt)
		case relayInDoubt(err):
			msg.TriedAt = tried // a session update can confirm a lost reply immediately
			s.deferSupervisionHoldLease(to, res.holdLease, false)
		}
		return false, err
	}
	if err != nil && !relayInDoubt(err) {
		return false, err
	}
	msg.TriedAt = tried
	if confirmed, _ := s.confirmSupervisionRelay(ctx, machine, to, msg, res, round, err != nil); confirmed {
		return false, nil
	}
	msg.DoubtedAt = tried
	s.noteDoubt(to, *msg, tried)
	s.deferSupervisionHoldLease(to, res.holdLease, res.Queued)
	if res.Queued {
		s.releaseStaleQueuedOwnerTurn(machine, to, msg.TriedAt)
	}
	if err == nil {
		err = errSupervisionRelayUnconfirmed
	}
	return false, err
}

// tryQueuedRelay sends the queue head after reconciliation and updates head to its saved pre-send state.
// A positive wait keeps the returned message queued for another drain.
func (s *Service) tryQueuedRelay(ctx context.Context, machine, to string, head *relayMsg) (relayMsg, time.Duration, error) {
	return s.tryQueuedRelayText(ctx, machine, to, head, *head)
}

func (msg *relayMsg) clearAttemptState() {
	msg.TriedAt, msg.DoubtedAt, msg.LookAfter = time.Time{}, time.Time{}, time.Time{}
	msg.Looks, msg.ConfirmFails, msg.DeliveryQueued = 0, 0, false
}

// tryQueuedRelayText separates the durable queue identity from the exact text
// sent. A continuation can change to a no-retry notice without making the head
// either unremovable after success or stale after a restart.
func (s *Service) tryQueuedRelayText(ctx context.Context, machine, to string, head *relayMsg, msg relayMsg) (relayMsg, time.Duration, error) {
	queued := *head
	if err := s.noteTodoRelay(ctx, msg, false); err != nil {
		return queued, relayRetryGap, err
	}
	previous := msg
	if supervisequeue.PrepareRetryAttempt(&msg.TriedAt, &msg.DoubtedAt, s.relays.clock().UTC()) {
		s.handoverRetried(msg.Handover)
	}
	msg.Looks, msg.LookAfter, msg.DeliveryQueued = 0, time.Time{}, false

	// The draining head is reserved for this try. A manager stopped during the send must find the mark on restart.
	b := &s.relays
	b.mu.Lock()
	q := b.st.Queue[to]
	if !b.loaded || len(q) == 0 || !sameRelayValue(q[0], queued) {
		// A reload can invalidate the selection before the attempt is saved. Let the next drain pick again.
		b.mu.Unlock()
		return queued, relayRetryGap, nil
	}
	q[0] = msg
	err := s.saveRelayLocked()
	if err != nil {
		q[0] = queued
	}
	current := b.st.Queue[to]
	owned := len(current) > 0 && sameRelayValue(current[0], msg)
	b.mu.Unlock()
	if err != nil || !owned {
		return queued, relayRetryGap, err // CAS may have saved a newer head, not this attempt
	}
	*head = msg
	if held, err := s.holdMainBackground(ctx, to, msg); held {
		if err != nil {
			return msg, relayRetryGap, err
		}
		return msg, 0, nil
	}
	res, round, err := s.sendRelay(ctx, machine, to, msg)
	if !previous.TriedAt.IsZero() && !supervisequeue.OriginUnavailable(err) {
		s.logf("relay to %s: no match after %d transcript checks; retried", short(to), relayLookLimit)
	}
	if err != nil && !relayInDoubt(err) {
		if relayFailureOf(err) == relayFailedSetup && sendNotTaken(err) {
			previous.clearAttemptState()
			s.forgetDoubt(to, previous)
		}
		// A refusal does not add any doubt. Retain the earlier try's mark, unless setup proved nothing started.
		return previous, 0, err
	}
	if msg.Tool != superviseTool && (!res.Queued || !msg.standalonePermission()) {
		if err == nil && !res.Queued {
			s.relayDelivered(ctx, to, msg)
			return msg, 0, nil
		}
		msg.DeliveryQueued = res.Queued
		if res.Queued {
			s.releaseStaleQueuedOwnerTurn(machine, to, msg.TriedAt)
		}
		if landed, wait := s.lookForRelay(machine, to, &msg); !landed {
			s.recordQueuedDoubt(to, &msg)
			s.deferSupervisionHoldLease(to, res.holdLease, res.Queued)
			return msg, wait, nil
		}
		return msg, 0, nil
	}
	confirmed, wait := s.confirmSupervisionRelay(ctx, machine, to, &msg, res, round, err != nil)
	if confirmed {
		return msg, 0, nil
	}
	if !msg.DeliveryQueued && (!previous.TriedAt.IsZero() || !previous.DoubtedAt.IsZero()) {
		msg.ConfirmFails++
	}
	if !msg.DeliveryQueued && msg.ConfirmFails >= supervisionConfirmRetryLimit {
		_ = s.rollbackSupervisionHold(context.Background(), to, res.holdLease)
		s.dropPendingSupervisionHold(context.Background(), to, relayMsgID(to, msg))
		return msg, 0, errSupervisionConfirmExhausted
	}
	s.recordQueuedDoubt(to, &msg)
	s.deferSupervisionHoldLease(to, res.holdLease, res.Queued)
	if res.Queued {
		s.releaseStaleQueuedOwnerTurn(machine, to, msg.TriedAt)
	}
	return msg, wait, nil
}

// relayLanded says whether an earlier try of msg that ended in doubt has gone in since: its line may come after the
// look (relaySettled), and a node restarted in between no longer knows the once_id. Found, it is noted as delivered.
func (s *Service) relayLanded(machine, to string, msg relayMsg) bool {
	b := &s.relays
	b.mu.Lock()
	tried, ok := b.doubted[relayMsgID(to, msg)]
	b.mu.Unlock()
	if !ok && !msg.DoubtedAt.IsZero() {
		tried, ok = msg.DoubtedAt, true // the durable head survived a manager restart
	}
	if !ok && msg.Withdrawn && !msg.At.IsZero() {
		// The original send may have landed just before a restart removed the process, after withdrawal but before the
		// queue head was removed. No doubt was recorded for that acknowledged send; its original timestamp still bounds
		// the transcript lookup, so an older identical line is not accepted as this delivery.
		tried, ok = msg.At, true
	}
	if !ok {
		return false
	}
	msg.TriedAt = tried
	landed, err := s.relayArrived(machine, to, msg)
	if err != nil || !landed || !s.confirmTodoRelay(context.Background(), msg) {
		return false
	}
	s.logf("relay to %s: transcript confirmed an earlier try in doubt; queue retirement pending", short(to))
	s.relayDelivered(context.Background(), to, msg)
	s.forgetDoubt(to, msg)
	return true
}

func (s *Service) forgetDoubt(to string, msg relayMsg) {
	b := &s.relays
	b.mu.Lock()
	delete(b.doubted, relayMsgID(to, msg))
	b.mu.Unlock()
}
