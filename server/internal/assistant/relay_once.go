package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/relayfold"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Every try carries the same once_id. The node caches the receipt until expiry or restart.
// The queue also saves the start of a try before sending and checks the transcript when the outcome is in doubt.
// A line can appear late even after a successful read, so only complete misses count toward a retry.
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

// One-shot probes read live history independently of the queued scan, possibly on another session.
func (s *Service) relayArrived(machine, to string, msg relayMsg) (bool, error) {
	msg.ScanFrom, msg.ScanThrough = 0, 0
	return s.scanRelayWithin(context.Background(), machine, to, &msg)
}

func (s *Service) scanRelayWithin(ctx context.Context, machine, to string, msg *relayMsg, leader ...string) (bool, error) {
	text := strings.TrimSpace(relayDeliveryText(*msg, s.quoteWords(ctx, msg.Quote)))
	approvalResult := msg.Tool == askAnswerTool && strings.HasPrefix(msg.From, approvalResultFrom)
	want := agentdelivery.RelayMatchWords(text, msg.Text, approvalResult)
	ctx, cancel := context.WithTimeout(withLiveHistoryRead(ctx), relayCheckWait)
	defer cancel()
	return agentdelivery.ScanRelayTranscript(ctx, relayMsgID(to, *msg), msg.From, text, want, msg.TodoDeliveryID,
		supervisequeue.TranscriptCutoffSince(msg.TriedAt, msg.DoubtedAt), relayClockSlack, approvalResult,
		msg.Tool == "conversation_send" || msg.Tool == "conversation_new", 10, &msg.ScanFrom, &msg.ScanThrough,
		func(ctx context.Context, _, beforeSeq int) ([]proto.Item, bool, error) {
			var page historyPage
			err := s.call(ctx, machine, DeviceSessionItems, agentdelivery.RelayTranscriptPageParams(to, beforeSeq), &page)
			if err == nil && (page.Partial || page.Fallback) {
				err = errors.New("incomplete live transcript")
			}
			if len(leader) > 0 {
				page.Items = supervisequeue.LeaderItems(page.Items, leader[0])
			}
			return page.Items, page.HasMore != nil && *page.HasMore, err
		})
}

// errSupervisionRelayUnconfirmed marks a supervision send whose RPC returned without a matching user item in the
// destination transcript. It is not a refusal; the caller persists the relay with its attempt state for reconciliation.
var errSupervisionRelayUnconfirmed = errors.New("supervision send not confirmed in transcript")

var errRelayQueued = errors.New("the receiving conversation queued the message")

func (msg relayMsg) attemptWaitKey() string {
	return supervisequeue.AttemptWaitKey((*relayMessage)(&msg))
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

// Only a complete miss can advance the retry budget.
func (s *Service) lookForRelay(ctx context.Context, machine, to string, msg *relayMsg) (bool, time.Duration) {
	target := s.relayTarget(machine, to, *msg)
	landed, err := s.scanTarget(ctx, &target, msg)
	if err != nil {
		wait := deferRelayScan(s, to, msg, err)
		supervisequeue.NobodyToRead((*relayMessage)(msg), approvalResultFrom, err)
		return false, wait
	}
	msg.ScanFrom, msg.ScanThrough, msg.ReadFailures = 0, 0, 0
	if landed {
		if !s.confirmTodoRelay(ctx, *msg) {
			return false, deferRelayScan(s, to, msg, nil)
		}
		s.logf("relay to %s: transcript confirmed a try in doubt; queue retirement pending", short(to))
		if !s.confirmedRelay(ctx, target, *msg, false) {
			return false, deferRelayScan(s, to, msg, errSupervisionRelayUnconfirmed)
		}
		return true, 0
	}
	if msg.Withdrawn {
		return false, 0
	}
	return false, s.advanceRelayLookFor(target.caller.MachineID, to, msg)
}

func deferRelayScan(s *Service, to string, msg *relayMsg, err error) time.Duration {
	if err == nil {
		err = errors.New("pending to-do acknowledgment")
	}
	pending := errors.Is(err, agentdelivery.ErrRelayScanPending)
	if !pending {
		s.logf("relay to %s: message %s: transcript check failed: %v", short(to), relayMsgID(to, *msg), err)
	}
	return supervisequeue.DeferRelayScan((*relayMessage)(msg), s.relays.clock().UTC(), relayLookGap, relayLookLimit, pending)
}

func (s *Service) advanceRelayLookFor(machine, to string, msg *relayMsg) time.Duration {
	return supervisequeue.RecordRelayMiss((*relayMessage)(msg), s.relays.clock().UTC(), relayLookGap, relayDeliveryQueuedMaxWait, relayLookLimit,
		func() bool { return s.targetIdleParkedRuntimeQueue(machine, to) }, func(elapsed time.Duration) {
			s.logf("relay to %s: queued delivery unconfirmed after %s; releasing queued wait", short(to), elapsed.Truncate(time.Second))
		})
}

// The node receipt and every subsequent scan share the installation's machine.
func (s *Service) relayTarget(machine, to string, msg relayMsg) supervisionEnd {
	target := supervisionEnd{key: to, caller: SessionRef{MachineID: machine, SessionID: to}}
	// Match sendRelay's lease admission, including a queued standalone permission.
	if msg.holdsSupervisionTurn() {
		b := &s.supervise
		b.mu.Lock()
		target.hold = b.leases().Lookup(to, relayMsgID(to, msg))
		b.mu.Unlock()
		if r := target.hold.receipt; r != nil {
			_, target.caller.SessionID, _ = r.Route()
			target.caller.MachineID = target.hold.Machine
		} else if machine == "" {
			target.caller.MachineID = s.directionMachineNow(context.Background(), to)
		}
	}
	return target
}

func (s *Service) scanTarget(ctx context.Context, target *supervisionEnd, msg *relayMsg) (bool, error) {
	return supervisequeue.ScanDelivery(target.hold.receipt, target.key, relayMsgID(target.key, *msg), &target.caller.SessionID, (*relayMessage)(msg),
		func(id string, m *relayMessage) (bool, error) {
			return s.scanRelayWithin(ctx, target.caller.MachineID, id, (*relayMsg)(m))
		}, func() {
			b := &s.supervise
			b.mu.Lock()
			b.holdsDirty = true
			_ = s.saveSupervisionHoldsLocked(context.Background())
			b.retirements.Unlock(&b.mu)
		})
}

func (s *Service) confirmedRelay(ctx context.Context, target supervisionEnd, msg relayMsg, queued bool) bool {
	if msg.Tool == superviseTool {
		msg.DeliveryQueued = queued
		h := target.hold
		if h.receipt != nil && !s.bindSupervisionReceiver(ctx, target.key, supervisionHoldLease{h.At, h.RelayID}, target.caller.SessionID, true) {
			_, owner, confirmed := h.receipt.Route()
			return confirmed && owner == target.caller.SessionID
		}
		ctx = context.WithValue(ctx, backgroundDeliveryKey{relayMsgID(target.key, msg)}, target)
	}
	s.relayDelivered(ctx, target.key, msg)
	target.hold.receipt.Confirm(target.caller.SessionID)
	return true
}

// confirmSupervisionRelay checks the destination transcript after a supervision send, including a successful RPC
// return (#12567). Only a durable queue can take over delivery without a transcript item (#33163).
func (s *Service) confirmSupervisionRelay(ctx context.Context, machine, to string, msg *relayMsg, res superviseRoundReply, round, inDoubt bool) (bool, time.Duration) {
	target := s.relayTarget(machine, to, *msg)
	if !res.holdLease.at.IsZero() && !target.hold.At.Equal(res.holdLease.at) {
		return false, relayLookGap
	}
	target.caller.SessionID = cmp.Or(res.SessionID, target.caller.SessionID)
	if supervisequeue.QueuedReceiptCompletesSupervision(msg.Tool == superviseTool, res.Queued, res.QueuedDurable, inDoubt) {
		msg.DeliveryQueued = true
		if s.confirmTodoRelay(ctx, *msg) {
			s.deferSupervisionHoldLease(to, res.holdLease, true)
			if !s.confirmedRelay(ctx, target, *msg, true) {
				return false, deferRelayScan(s, to, msg, errSupervisionRelayUnconfirmed)
			}
			s.delivery().Settled(relayMsgID(to, *msg))
			return true, 0
		}
		return false, s.advanceRelayLookFor(target.caller.MachineID, to, msg)
	}
	check := func() (bool, error) { return s.scanTarget(ctx, &target, msg) }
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
		if !s.confirmedRelay(ctx, target, *msg, false) {
			return false, deferRelayScan(s, to, msg, errSupervisionRelayUnconfirmed)
		}
		return true, 0
	}
	msg.DeliveryQueued = res.Queued || msg.DeliveryQueued
	if err != nil || landed {
		return false, deferRelayScan(s, to, msg, err)
	}
	return false, s.advanceRelayLookFor(target.caller.MachineID, to, msg)
}

func (s *Service) recordQueuedDoubt(to string, msg *relayMsg) (saved bool) {
	b := &s.relays
	b.mu.Lock()
	id := relayMsgID(to, *msg)
	triedAt := b.tries.NoteDoubt(id, cmp.Or(msg.DoubtedAt, msg.TriedAt))
	if msg.holdsSupervisionTurn() {
		msg.DoubtedAt = triedAt
		// Keep the doubt with the durable queue head too. A restart loses b.tries, and a confirmation may rewrite
		// the head's signals while this send is in flight; neither may turn a late-visible original into a replay (#5732).
		q := b.st.Queue[to]
		if i := slices.IndexFunc(q, func(m relayMsg) bool { return relayMsgID(to, m) == id }); i >= 0 {
			supervisequeue.SaveCheck((*relayMessage)(&q[i]), (*relayMessage)(msg))
			saved = s.saveRelayBestEffortLocked() == nil
		}
	}
	b.mu.Unlock()
	return saved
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
	if !msg.fromPerson() && s.refusalStops(ctx, machine, to) {
		return false, safetyrefusal.ErrWaits
	}
	if _, hold, _ := s.maybeCompactMainBeforeRelay(ctx, machine, to, *msg, false); hold {
		return false, &rpc.Error{Code: assistantwire.CodeConversationCompacting, Message: i18n.T(s.lang(ctx), "assistant-start.compacting")}
	}
	tried := s.relays.clock().UTC()
	if msg.Tool == superviseTool && msg.OnceID == "" {
		msg.OnceID = relayMsgID(to, *msg)
	}
	res, round, err := s.sendRelay(ctx, machine, to, *msg)
	if until := models.RelayWaitUntil(err); !until.IsZero() {
		msg.LookAfter = until
		return false, err
	}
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
	s.delivery().NoteDoubt(relayMsgID(to, *msg), tried)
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

func (msg *relayMsg) clearAttemptState() { supervisequeue.ClearRelayAttempt((*relayMessage)(msg)) }

// tryQueuedRelayText separates the durable queue identity from the exact text
// sent. A continuation can change to a no-retry notice without making the head
// either unremovable after success or stale after a restart.
func (s *Service) tryQueuedRelayText(ctx context.Context, machine, to string, head *relayMsg, msg relayMsg) (relayMsg, time.Duration, error) {
	queued := *head
	if err := s.noteTodoRelay(ctx, msg, false); err != nil {
		return queued, relayRetryGap, err
	}
	previous := msg
	msg.CancellationCount = 0
	if supervisequeue.PrepareRetryAttempt(&msg.TriedAt, &msg.DoubtedAt, s.relays.clock().UTC()) {
		s.handovers.Retried(msg.Handover)
	}
	msg.Looks, msg.LookAfter, msg.DeliveryQueued = 0, time.Time{}, false
	msg.ScanFrom, msg.ScanThrough, msg.ReadFailures = 0, 0, 0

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
	if msg.Tool == "conversation_send" {
		msg.CancellationCount = supervisequeue.CountCancellation(err, previous.CancellationCount)
	}
	previous.CancellationCount = msg.CancellationCount
	if until := models.RelayWaitUntil(err); !until.IsZero() {
		previous.LookAfter = until
		return previous, max(time.Until(until), time.Millisecond), nil
	}
	if !previous.TriedAt.IsZero() && !supervisequeue.OriginUnavailable(err) {
		code, _ := supervisequeue.ErrorCode(err)
		s.logf("relay to %s: message %s retry attempted: failed=%t code=%q queued=%t", short(to), relayMsgID(to, msg), err != nil, code, res.Queued)
	}
	if err != nil && !relayInDoubt(err) {
		if relayFailureOf(err) == relayFailedSetup && sendNotTaken(err) {
			previous.clearAttemptState()
			s.delivery().Settled(relayMsgID(to, previous))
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
		if landed, wait := s.lookForRelay(ctx, machine, to, &msg); !landed {
			s.recordQueuedDoubt(to, &msg)
			s.deferSupervisionHoldLease(to, res.holdLease, res.Queued)
			return msg, wait, nil
		}
		return msg, 0, nil
	}
	if supervisequeue.QueuedReceiptCompletesSupervision(msg.Tool == superviseTool, res.Queued, res.QueuedDurable, err != nil) {
		// Save the node's durable acceptance before any subsequent acknowledgment can fail.
		msg.DeliveryQueued, head.DeliveryQueued = true, true
		if !s.recordQueuedDoubt(to, &msg) {
			s.deferSupervisionHoldLease(to, res.holdLease, true)
			return msg, relayWriteBackoff, nil
		}
	}
	confirmed, wait := s.confirmSupervisionRelay(ctx, machine, to, &msg, res, round, err != nil)
	if confirmed {
		return msg, 0, nil
	}
	msg.ConfirmPending = !msg.DeliveryQueued && (!previous.TriedAt.IsZero() || !previous.DoubtedAt.IsZero())
	if exhausted, _ := supervisequeue.FinishRetry((*relayMessage)(&msg), supervisionConfirmRetryLimit, s.relayTarget(machine, to, msg).hold.receipt); exhausted {
		_ = s.rollbackSupervisionHold(context.Background(), to, res.holdLease)
		s.dropPendingSupervisionHold(context.Background(), to, res.holdLease)
		return msg, 0, errSupervisionConfirmExhausted
	}
	s.recordQueuedDoubt(to, &msg)
	s.deferSupervisionHoldLease(to, res.holdLease, res.Queued)
	if res.Queued {
		s.releaseStaleQueuedOwnerTurn(machine, to, msg.TriedAt)
	}
	return msg, wait, nil
}

// A withdrawal cancels replay, but an incomplete scan still owns the head.
func (s *Service) checkWithdrawn(ctx context.Context, machine, to string, msg *relayMsg) (bool, time.Duration) {
	tried, _ := s.delivery().Doubted(relayMsgID(to, *msg))
	msg.TriedAt = cmp.Or(tried, msg.DoubtedAt, msg.TriedAt, msg.At)
	if msg.TriedAt.IsZero() {
		return false, 0
	}
	return s.lookForRelay(ctx, machine, to, msg)
}

func (s *Service) relayLanded(machine, to string, msg relayMsg) bool {
	found, _ := s.checkWithdrawn(context.Background(), machine, to, &msg)
	return found
}
