package a2ahop

import (
	"context"
	"fmt"
	"sync"
	"time"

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

// Wake timing policy. The three windows/caps are constants; SenderMax is a
// mutable var so white-box tests can tighten the per-sender cap.
const (
	WakeCoalesceWindow = 15 * time.Second
	WakeRateWindow     = 10 * time.Minute
	WakeTargetMax      = 6
)

// WakeSenderMax limits assistant conversation wakes per sender across all
// targets per WakeRateWindow. It is mutable for tests.
var WakeSenderMax = 10

type a2aWakeFailure struct {
	until  time.Time
	reason string
}

// a2aWakeBook coordinates coalescing, failure cooldowns, and rate limits for A2A wakes of
// idle-released assistant conversations. Zero value is ready to use.
type a2aWakeBook struct {
	groups GroupTurns
	Mu     sync.Mutex
	NowFn  func() time.Time
	// SenderMax overrides the per-sender cap when positive; zero uses the
	// WakeSenderMax default. It is exported so the root package's white-box
	// tests can tighten the cap on the shared book.
	SenderMax  int
	book       relaypriority.WakeBook
	failedWake map[a2aRef]a2aWakeFailure
}

// senderMax resolves the book-specific override or the package default.
func (b *a2aWakeBook) senderMax() int {
	if b.SenderMax > 0 {
		return b.SenderMax
	}
	return WakeSenderMax
}

// Clock returns the book's clock, overridden by tests via NowFn.
func (b *a2aWakeBook) Clock() time.Time { return b.clock() }

func (b *a2aWakeBook) clock() time.Time {
	b.Mu.Lock()
	fn := b.NowFn
	b.Mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

// SetClockForTest installs a deterministic clock. It is a test seam.
func (b *a2aWakeBook) SetClockForTest(fn func() time.Time) {
	b.Mu.Lock()
	b.NowFn = fn
	b.Mu.Unlock()
}

// IsInFlight reports whether target has an in-flight wake.
func (b *a2aWakeBook) IsInFlight(target Ref) bool { return b.isInFlight(target) }

// IsCoalesced reports whether target's wake is inside the coalesce window.
func (b *a2aWakeBook) IsCoalesced(target Ref, now time.Time) bool {
	return b.isCoalesced(target, now)
}

func a2aWakeKey(r a2aRef) [2]string { return [2]string{r.Machine, r.Session} }

func (b *a2aWakeBook) isInFlight(target a2aRef) bool {
	return b.book.IsInFlight(a2aWakeKey(target))
}

func (b *a2aWakeBook) isCoalesced(target a2aRef, now time.Time) bool {
	return b.book.IsCoalesced(a2aWakeKey(target), now, WakeCoalesceWindow)
}

func (b *a2aWakeBook) failedCooldown(target a2aRef, now time.Time) (string, bool) {
	b.Mu.Lock()
	defer b.Mu.Unlock()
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
	return b.book.CheckRate(a2aWakeKey(target), senderKey, now, WakeRateWindow, WakeTargetMax, b.senderMax())
}

func (b *a2aWakeBook) begin(target a2aRef, senderKey string, now time.Time) (bool, string) {
	if b.book.IsCoalesced(a2aWakeKey(target), now, WakeCoalesceWindow) {
		return false, a2aWakeCoalescedWaitingReason
	}
	b.Mu.Lock()
	reason, cooling := b.failedCooldownLocked(target, now)
	b.Mu.Unlock()
	if cooling {
		return false, reason
	}
	proceed, waitReason := b.book.Begin(a2aWakeKey(target), senderKey, now, WakeCoalesceWindow, WakeRateWindow, WakeTargetMax, b.senderMax())
	if !proceed {
		return false, waitReason
	}
	b.Mu.Lock()
	delete(b.failedWake, target)
	b.Mu.Unlock()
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
	b.Mu.Lock()
	defer b.Mu.Unlock()
	if b.failedWake == nil {
		b.failedWake = map[a2aRef]a2aWakeFailure{}
	}
	b.failedWake[target] = a2aWakeFailure{
		until:  cooldownBase.Add(WakeCoalesceWindow),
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

func (s *Engine) A2ATargetMachineOffline(ctx context.Context, to a2aRef) bool {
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
func (s *Engine) A2AEndpointRefusal(ctx context.Context, cfg assistantwire.A2AConfig, to a2aRef) error {
	if to.Session == "" || !s.A2AMachineAllowed(ctx, cfg, to.Machine) {
		return errA2AUnavailable
	}
	if machine := s.logicalExecutionMachine(ctx, to.Machine, to.Session); machine != to.Machine && !s.A2AMachineAllowed(ctx, cfg, machine) {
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
func (s *Engine) A2APlanDelivery(ctx context.Context, t *a2aTask, sess proto.Session, now time.Time) (reason string, disconnected bool, err error) {
	to := t.Target()
	if s.A2ATargetMachineOffline(ctx, to) {
		return a2aComputerOfflineWaitingReason, true, nil
	}
	if sess.Assistant && s.A2AOwnerTurnActive(to.Session, now) && !(t.UrgentInterrupt && t.Interrupt && relaypriority.OwnerTurnPreemptAllowed(relaypriority.BoolPtrOn(s.settings(ctx).RelayNoInterruptOwnerTurn), true, t.OwnerAuthorized)) {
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
func (s *Engine) A2AOwnerTurnActive(sessionID string, now time.Time) bool {
	return s.d.OwnerTurnActive(sessionID, now)
}

// a2aCheckHop checks the shared relay hop and round-trip limits before creating a peer A2A task,
// preventing two sessions from waking each other back and forth indefinitely without the owner speaking.
// The relay book and its lock stay in the root adapter; the engine supplies the pure policy thresholds
// and the external-owner-turn proof callback.
func (s *Engine) A2ACheckHop(ctx context.Context, from, to a2aRef) (int, bool, error) {
	if from.Session == "" || to.Session == "" {
		return 0, false, nil
	}
	now := time.Now().UTC()
	settings := s.settings(ctx)
	fromMain := settings.Main != "" && settings.Main == from.Session
	maxHops := autonomy.RelayMaxHops(settings.OrchestrationPolicy, relayMaxHops)
	return s.d.CheckHop(ctx, from, to, now, fromMain, maxHops, func(hp Hop, lastReset string) (string, bool, bool) {
		return s.A2AVerifyExternalOwnerTurn(ctx, from, hp, lastReset)
	})
}

// a2aVerifyExternalOwnerTurn reads the caller's recent transcript and, for text long enough to search, asks the
// node whether another Agent's tool call carried it. Every error, timeout, offline node or incomplete answer fails
// closed. The caller is known to be a non-assistant session and over its hop limit.
func (s *Engine) A2AVerifyExternalOwnerTurn(ctx context.Context, from a2aRef, hp relayHop, lastReset string) (string, bool, bool) {
	row, ok := s.A2ASessionRow(ctx, from)
	if !ok || row.Assistant {
		return "", false, false
	}
	return Verify(ctx, from.Session,
		func(readCtx context.Context) ([]proto.Item, error) { return s.A2AItems(readCtx, from) },
		func(senderCtx context.Context, query proto.SenderQuery) (proto.SendersResult, error) {
			var found proto.SendersResult
			err := s.call(senderCtx, from.Machine, proto.MethodSessionsSenders,
				proto.SendersRequest{Lines: []proto.SenderQuery{query}}, &found)
			return found, err
		}, hp.LastDeliveryID, hp.At, lastReset)
}

func (s *Engine) A2AConsumeHopAnswer(ctx context.Context, fromSession string) {
	s.d.ConsumeHopAnswer(ctx, fromSession)
}

// a2aRecordDeliveredHop records a delivered peer A2A message or returning status in the shared
// relay hop book and A2A round-trip history so subsequent hops and ping-pong exchanges are bounded.
// The root adapter owns the locked book mutation and best-effort persistence.
func (s *Engine) A2ARecordDeliveredHop(ctx context.Context, t *a2aTask, e a2aEvent) {
	s.d.RecordDeliveredHop(ctx, t, e)
}

// a2aAssistantWakeModel applies the assistant conversation's saved model pick, background model,
// or main-chat model when waking an idle-released assistant conversation (matching sendRelay).
func (s *Engine) A2AAssistantWakeModel(ctx context.Context, machine, sid string, params map[string]any) error {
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

func (s *Engine) A2ASetWaitingReason(ctx context.Context, st a2aStore, t *a2aTask, i int, reason string) (bool, error) {
	if t.Events[i].DeliveryReason == reason {
		return false, nil
	}
	t.Events[i].DeliveryReason = reason
	return true, s.A2ASave(ctx, st, t)
}
