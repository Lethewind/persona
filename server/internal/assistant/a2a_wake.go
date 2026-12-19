package assistant

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	a2aComputerOfflineWaitingReason  = relaypriority.ComputerOfflineWaitingReason
	a2aNonAssistantOfflineReason     = relaypriority.NonAssistantOfflineReason
	a2aAssistantStoppedWaitingReason = relaypriority.AssistantStoppedWaitingReason
	a2aSessionStoppedWaitingReason   = relaypriority.SessionStoppedWaitingReason
	a2aOwnerTurnWaitingReason        = relaypriority.OwnerTurnWaitingReason
	a2aWakingWaitingReason           = relaypriority.WakingWaitingReason
	a2aWakeCoalescedWaitingReason    = relaypriority.WakeCoalescedWaitingReason
	a2aTurnInterruptedWaitingReason  = relaypriority.TurnInterruptedWaitingReason
	a2aWakeModelWaitingReason        = relaypriority.WakeModelWaitingReason
)

var (
	// a2aWakeCoalesceWindow coalesces repeated wakes targeting the same idle-released
	// assistant conversation within a short burst.
	a2aWakeCoalesceWindow = 15 * time.Second
	// a2aWakeRateWindow is the sliding window for assistant conversation wake rate caps.
	a2aWakeRateWindow = 10 * time.Minute
	// a2aWakeTargetMax limits cold-start wakes per target assistant conversation per a2aWakeRateWindow.
	a2aWakeTargetMax = 6
	// a2aWakeSenderMax limits assistant conversation wakes per sender across all targets per a2aWakeRateWindow.
	a2aWakeSenderMax = 10
)

type a2aWakeFailure struct {
	until  time.Time
	reason string
}

// a2aWakeBook coordinates coalescing, failure cooldowns, and rate limits for A2A wakes of
// idle-released assistant conversations. Zero value is ready to use.
type a2aWakeBook struct {
	groups     a2ahop.GroupTurns
	mu         sync.Mutex
	nowFn      func() time.Time
	book       relaypriority.WakeBook
	failedWake map[a2aRef]a2aWakeFailure
}

func (b *a2aWakeBook) clock() time.Time {
	b.mu.Lock()
	fn := b.nowFn
	b.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func a2aWakeKey(r a2aRef) [2]string { return [2]string{r.Machine, r.Session} }

func (b *a2aWakeBook) isInFlight(target a2aRef) bool {
	return b.book.IsInFlight(a2aWakeKey(target))
}

func (b *a2aWakeBook) isCoalesced(target a2aRef, now time.Time) bool {
	return b.book.IsCoalesced(a2aWakeKey(target), now, a2aWakeCoalesceWindow)
}

func (b *a2aWakeBook) failedCooldown(target a2aRef, now time.Time) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.failedCooldownLocked(target, now)
}

func (b *a2aWakeBook) failedCooldownLocked(target a2aRef, now time.Time) (string, bool) {
	f, ok := b.failedWake[target]
	if !ok {
		return "", false
	}
	if now.Before(f.until) {
		return f.reason, true
	}
	delete(b.failedWake, target)
	return "", false
}

func (b *a2aWakeBook) checkRate(target a2aRef, senderKey string, now time.Time) (time.Duration, string) {
	return b.book.CheckRate(a2aWakeKey(target), senderKey, now, a2aWakeRateWindow, a2aWakeTargetMax, a2aWakeSenderMax)
}

func (b *a2aWakeBook) begin(target a2aRef, senderKey string, now time.Time) (bool, string) {
	if b.book.IsCoalesced(a2aWakeKey(target), now, a2aWakeCoalesceWindow) {
		return false, a2aWakeCoalescedWaitingReason
	}
	b.mu.Lock()
	reason, cooling := b.failedCooldownLocked(target, now)
	b.mu.Unlock()
	if cooling {
		return false, reason
	}
	proceed, waitReason := b.book.Begin(a2aWakeKey(target), senderKey, now, a2aWakeCoalesceWindow, a2aWakeRateWindow, a2aWakeTargetMax, a2aWakeSenderMax)
	if !proceed {
		return false, waitReason
	}
	b.mu.Lock()
	delete(b.failedWake, target)
	b.mu.Unlock()
	return true, ""
}

func (b *a2aWakeBook) finish(target a2aRef, senderKey string, startedAt time.Time, refundRate bool, failureReason string) {
	var finishedAt time.Time
	if refundRate {
		finishedAt = b.clock()
	}
	b.book.Finish(a2aWakeKey(target), senderKey, startedAt, refundRate)
	if !refundRate {
		return
	}
	b.book.RefundLastWake(a2aWakeKey(target), startedAt)
	cooldownBase := startedAt
	if finishedAt.After(cooldownBase) {
		cooldownBase = finishedAt
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failedWake == nil {
		b.failedWake = map[a2aRef]a2aWakeFailure{}
	}
	b.failedWake[target] = a2aWakeFailure{
		until:  cooldownBase.Add(a2aWakeCoalesceWindow),
		reason: failureReason,
	}
}

func (b *a2aWakeBook) abort(target a2aRef, senderKey string, startedAt time.Time) {
	b.book.Finish(a2aWakeKey(target), senderKey, startedAt, true)
	b.book.RefundLastWake(a2aWakeKey(target), startedAt)
}

func a2aWakeSenderKey(t *a2aTask, request bool) string {
	if request {
		return t.Owner
	}
	return "session:" + t.TargetMachine + "/" + t.TargetSession
}

func a2aAssistantWakeAllowed(sess proto.Session, t *a2aTask, to a2aRef) bool {
	return relaypriority.A2AAssistantWakeAllowed(sess, a2aTaskSendable(sess, t, to))
}

func a2aCannotDeliverReason(sess proto.Session, request bool) string {
	return relaypriority.A2ACannotDeliverReason(sess, request)
}

func (s *Service) a2aTargetMachineOffline(ctx context.Context, to a2aRef) bool {
	machine := s.logicalExecutionMachine(ctx, to.Machine, to.Session)
	if s.fleetOn() {
		return s.computerState(machine).state == standingComputerOffline
	}
	dev, ok := s.machineByName(ctx, machine)
	return ok && !dev.Online && !dev.Reachable
}

// a2aEndpointRefusal returns errA2AUnavailable with a truthful reason when to was explicitly
// deleted or archived, while keeping generic errA2AUnavailable for out-of-scope, DenyMainRead
// space, guest, hidden, or subagent targets so those sessions' existence is never leaked.
func (s *Service) a2aEndpointRefusal(ctx context.Context, cfg assistantwire.A2AConfig, to a2aRef) error {
	if to.Session == "" || !s.a2aMachineAllowed(ctx, cfg, to.Machine) {
		return errA2AUnavailable
	}
	if machine := s.logicalExecutionMachine(ctx, to.Machine, to.Session); machine != to.Machine && !s.a2aMachineAllowed(ctx, cfg, machine) {
		return errA2AUnavailable
	}
	if space, _ := s.selfSpace(ctx, to.Session); space != "" && s.trackPolicy(ctx, space).DenyMainRead {
		return errA2AUnavailable
	}
	if _, guest, err := s.guestOf(ctx, to.Machine, to.Session); err != nil || guest {
		return errA2AUnavailable
	}
	if s.isA2ASubagent(ctx, to) {
		return errA2AUnavailable
	}
	row, listed := s.nodeSession(to.Machine, to.Session)
	if listed {
		if sp := runSpace(row); (sp != "" && s.trackPolicy(ctx, sp).DenyMainRead) || row.IsSubagent || row.HiddenByDirectory() || s.hiddenByDirectory(to.Machine, row) {
			return errA2AUnavailable
		}
	}
	if _, deleted, _ := s.deletedConversation(ctx, to.Machine, to.Session); deleted || (listed && row.IsDeleted()) || s.conversationAvailable(ctx, to.Machine, to.Session) != nil {
		return fmt.Errorf("%w: the receiving session was deleted", errA2AUnavailable)
	}
	if arch, ok, _ := s.archivedRow(ctx, to.Machine, to.Session); (ok && arch.Archived) || s.isArchived(to.Session) || (listed && row.Archived) {
		return fmt.Errorf("%w: the receiving session is archived", errA2AUnavailable)
	}
	return errA2AUnavailable
}

// a2aPlanDelivery inspects the target session when a new request or reply is submitted via a2a_send.
// It returns the initial truthful waiting reason, whether the target computer is currently disconnected,
// and an error if waking an idle-released assistant conversation is currently blocked by the wake rate cap.
func (s *Service) a2aPlanDelivery(ctx context.Context, t *a2aTask, sess proto.Session, now time.Time) (reason string, disconnected bool, err error) {
	to := t.target()
	if s.a2aTargetMachineOffline(ctx, to) {
		return a2aComputerOfflineWaitingReason, true, nil
	}
	if sess.Assistant && s.a2aOwnerTurnActive(to.Session, now) && !(t.UrgentInterrupt && t.Interrupt && relaypriority.OwnerTurnPreemptAllowed(relaypriority.BoolPtrOn(s.settings(ctx).RelayNoInterruptOwnerTurn), true, t.OwnerAuthorized)) {
		return a2aOwnerTurnWaitingReason, false, nil
	}
	if sess.Status != proto.StatusOffline {
		return "", false, nil
	}
	if a2aAssistantWakeAllowed(sess, t, to) {
		if s.a2aWakes.isCoalesced(to, now) {
			return a2aWakeCoalescedWaitingReason, false, nil
		}
		if wait, limitReason := s.a2aWakes.checkRate(to, a2aWakeSenderKey(t, true), now); wait > 0 {
			return "", false, fmt.Errorf("%w: %s", errA2AUnavailable, limitReason)
		}
		if reason, cooling := s.a2aWakes.failedCooldown(to, now); cooling && reason != "" {
			return reason, false, nil
		}
		return a2aWakingWaitingReason, false, nil
	}
	return a2aCannotDeliverReason(sess, true), false, nil
}

// a2aOwnerTurnActive reports whether the owner currently has an active turn gate on assistant
// conversation sessionID (armed by userSpoke and cleared when ownerRoundsSeen observes the turn end,
// or when the safety limit expires).
func (s *Service) a2aOwnerTurnActive(sessionID string, now time.Time) bool {
	if sessionID == "" {
		return false
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	turn, ok := b.ownerTurns[sessionID]
	if !ok {
		return false
	}
	limits := b.timings()
	limit := turn.at.Add(limits.start)
	if turn.working {
		limit = turn.at.Add(limits.maxTurn)
	}
	if now.Before(limit) {
		return true
	}
	delete(b.ownerTurns, sessionID)
	return false
}

// a2aCheckHop checks the shared relay hop and round-trip limits before creating a peer A2A task,
// preventing two sessions from waking each other back and forth indefinitely without the owner speaking.
func (s *Service) a2aCheckHop(ctx context.Context, from, to a2aRef) (int, bool, error) {
	if from.Session == "" || to.Session == "" {
		return 0, false, nil
	}
	now := time.Now().UTC()
	fromMain := s.settings(ctx).Main != "" && s.settings(ctx).Main == from.Session
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return 0, false, nil
	}
	hop, answer := b.hopLocked(from.Session, to.Session, now)
	maxHops := autonomy.RelayMaxHops(s.settings(ctx).OrchestrationPolicy, relayMaxHops)
	if hop > maxHops && !fromMain {
		hp := b.st.Hops[from.Session]
		lastReset := b.external.Last(from.Session, now, relayHopMemory)
		b.mu.Unlock() // transcript and sender reads never run under the relay lock
		itemID, short, proven := s.a2aVerifyExternalOwnerTurn(ctx, from, hp, lastReset)
		resetAt := time.Now().UTC()
		b.mu.Lock()
		cur, exists := b.st.Hops[from.Session]
		if proven {
			// A delivery or another send may have changed the hop while we read; never clear a newer round.
			proven = s.relayLocked(ctx) && exists && cur.Hop == hp.Hop && cur.From == hp.From &&
				cur.LastDeliveryID == hp.LastDeliveryID && cur.At.Equal(hp.At) &&
				b.external.Claim(from.Session, lastReset, itemID, short, resetAt)
		}
		if !proven {
			return 0, false, fmt.Errorf(
				"%w: this would be hop %d from the user's own message (at most %d). Tell the user what you have instead",
				errA2AUnavailable, hop, maxHops,
			)
		}
		delete(b.st.Hops, from.Session)
		b.roundsFrom[from.Session] = resetAt
		s.saveRelayBestEffortLocked()
		hop, answer = 1, false
	} else if hop > maxHops {
		hop = maxHops
	}
	if n := b.a2aTurnsLocked(from.Session, to.Session, now); n > 2*relayRoundsMax {
		return 0, false, fmt.Errorf(
			"%w: these two sessions have gone back and forth more than %d times in the last %d minutes (no word from the user in between). Stop the exchange and tell the user where it stands",
			errA2AUnavailable, relayRoundsMax, int(relayRoundWindow.Minutes()),
		)
	}
	return hop, answer, nil
}

// a2aVerifyExternalOwnerTurn reads the caller's recent transcript and, for text long enough to search, asks the
// node whether another Agent's tool call carried it. Every error, timeout, offline node or incomplete answer fails
// closed. The caller is known to be a non-assistant session and over its hop limit.
func (s *Service) a2aVerifyExternalOwnerTurn(ctx context.Context, from a2aRef, hp relayHop, lastReset string) (string, bool, bool) {
	row, ok := s.a2aSessionRow(ctx, from)
	if !ok || row.Assistant {
		return "", false, false
	}
	return a2ahop.Verify(ctx, from.Session,
		func(readCtx context.Context) ([]proto.Item, error) { return s.a2aItems(readCtx, from) },
		func(senderCtx context.Context, query proto.SenderQuery) (proto.SendersResult, error) {
			var found proto.SendersResult
			err := s.call(senderCtx, from.Machine, proto.MethodSessionsSenders,
				proto.SendersRequest{Lines: []proto.SenderQuery{query}}, &found)
			return found, err
		}, hp.LastDeliveryID, hp.At, lastReset)
}

func (s *Service) a2aConsumeHopAnswer(ctx context.Context, fromSession string) {
	if fromSession == "" {
		return
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return
	}
	if hp, ok := b.st.Hops[fromSession]; ok && hp.From != "" {
		hp.From = ""
		b.st.Hops[fromSession] = hp
		s.saveRelayBestEffortLocked()
	}
}

// a2aRecordDeliveredHop records a delivered peer A2A message or returning status in the shared
// relay hop book and A2A round-trip history so subsequent hops and ping-pong exchanges are bounded.
func (s *Service) a2aRecordDeliveredHop(ctx context.Context, t *a2aTask, e a2aEvent) {
	if t == nil || t.Launch != nil || t.SourceSession == "" || t.TargetSession == "" || t.Hop <= 0 {
		return
	}
	fromSession, toSession := t.SourceSession, t.TargetSession
	isAnswer := t.HopAnswer
	if e.Kind != "message" {
		fromSession, toSession = t.TargetSession, t.SourceSession
		isAnswer = true
	}
	now := time.Now().UTC()
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return
	}
	if b.a2aSent == nil {
		b.a2aSent = map[[2]string][]time.Time{}
	}
	for k, ts := range b.a2aSent {
		kept := ts[:0]
		for _, at := range ts {
			if now.Sub(at) < relaySentKeep() {
				kept = append(kept, at)
			}
		}
		if len(kept) == 0 {
			delete(b.a2aSent, k)
		} else {
			b.a2aSent[k] = kept
		}
	}
	key := [2]string{fromSession, toSession}
	b.a2aSent[key] = append(b.a2aSent[key], now)

	hp := relayHop{Hop: t.Hop, At: now, From: fromSession, LastDeliveryID: a2aDeliveryID(t.ID, e.Seq)}
	if isAnswer {
		hp.From = ""
		if old, ok := b.st.Hops[toSession]; ok && now.Sub(old.At) <= relayHopMemory {
			hp.From = old.From
		}
	}
	b.st.Hops[toSession] = hp
	s.saveRelayBestEffortLocked()
}

func (b *relayBook) a2aTurnsLocked(from, to string, now time.Time) int {
	return relaypriority.CountDirectionTurns(from, to, now, relayRoundWindow, b.roundsFrom, b.sent, b.a2aSent)
}

// a2aAssistantWakeModel applies the assistant conversation's saved model pick, background model,
// or main-chat model when waking an idle-released assistant conversation (matching sendRelay).
func (s *Service) a2aAssistantWakeModel(ctx context.Context, machine, sid string, params map[string]any) error {
	pick, kept, err := s.models().ReadModelPick(ctx, machine, sid)
	if err != nil {
		return err
	}
	if !kept && proto.IsExternalLauncher(pick.Launcher) {
		return i18n.Err("external-adapter.scope_required")
	}
	if kept {
		return s.models().RelayOnPick(ctx, machine, sid, params, pick)
	}
	if s.isBackground(ctx, sid) {
		s.models().RelayBackgroundModel(ctx, machine, sid, params)
	} else if s.conversationModelPurpose(ctx, machine, sid) == models.PurposeMain {
		s.models().RelayMainModel(ctx, machine, sid, params)
	}
	return nil
}

func a2aIsManagedWaitingReason(reason string) bool {
	return relaypriority.IsManagedWaitingReason(reason)
}

func (s *Service) a2aSetWaitingReason(ctx context.Context, st a2aStore, t *a2aTask, i int, reason string) (bool, error) {
	if t.Events[i].DeliveryReason == reason {
		return false, nil
	}
	t.Events[i].DeliveryReason = reason
	return true, s.a2aSave(ctx, st, t)
}
