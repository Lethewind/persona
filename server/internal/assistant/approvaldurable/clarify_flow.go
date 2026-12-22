// Persona: layer application

package approvaldurable

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrClarifyUnavailable is the durable sentinel the root's errClarifyUnavailable
// aliases; a dead/reserved/terminal card cannot take a question.
var ErrClarifyUnavailable = errors.New("this approval cannot take a question")

// ErrApprovalClarifying is the non-final wait outcome the root's
// errApprovalClarifying aliases: the original tool call returns while the card
// stays pending for the owner's answer.
var ErrApprovalClarifying = errors.New("approval is clarifying")

// This file converges the clarification wait/detach/attempt orchestration
// (Stage 2 APPR-1, #34788) into the durable component. The state transitions
// themselves live on Prepared (clarify_state.go); the flow below owns the
// locked orchestration and reaches the rest of the assistant only through
// ClarifyPort and the ClarifyCard handle. Both are local seams: the frozen Host
// width test counts only the interface literally named Host.
//
// ClarifyCard is the durable view of the root's fleet pending card. The root
// *pending implements it; IxPtr points at the live interaction so in-place
// deadline mutations keep their original semantics under the fleet mutex.

// ClarifyCard is the subset of a fleet pending card the clarify/resolve flow touches.
type ClarifyCard interface {
	IxPtr() *proto.Interaction
	Prepared() *Prepared
	Claimed() bool
	SetClaimed(bool)
	Orphaned() bool
	HandedToOwner() bool

	Resolution() *proto.Resolution
	SetResolution(*proto.Resolution)
	Resolved() chan struct{}
	SetResolved(chan struct{})
	Done() chan proto.Resolution

	EndedBy() string
	SetEndedBy(string)
	Expired() bool
	SetExpired(bool)
	SetAnswered(by, reason string)
}

// ClarifyPort is what the clarify flow takes from the root: the platform base
// plus the fleet lock/identity and the journal/deadline/notification effects.
type ClarifyPort interface {
	platform.Base

	FleetLock()
	FleetUnlock()
	CardByID(id string) ClarifyCard
	CardCurrent(card ClarifyCard) bool

	WaitingWindow() time.Duration
	InitialWait() time.Duration
	PersistentOwnerProposal(ix proto.Interaction) bool
	DispatchConversationScheduled(ctx context.Context, machine, session string) bool

	StartApprovalJournal(ctx context.Context, ix proto.Interaction, waitingUntil time.Time) error
	UpdateInteractionDeadline(ctx context.Context, id string, createdAt time.Time, deadline time.Time) error
	UpdatePreparedExpiry(ctx context.Context, card ClarifyCard, deadline time.Time) error
	JournalAborted(ctx context.Context, ix proto.Interaction)

	JournalStarted(ctx context.Context, ix proto.Interaction) error
	PrepareClarifySend(ctx context.Context, ix proto.Interaction, text, clientMsgID, cardID string, origin *ClarificationOrigin) (ClarifySend, error)
	UserSpoke(ctx context.Context, machine, session string)
	JustMeSent(machine, session string)
	PausePreparedLocked(card ClarifyCard) bool
	ResumePreparedLocked(card ClarifyCard) (proto.Interaction, bool)
	PrevWorking(machine, session string) bool
	SameMachine(a, b string) bool
	SessionCardsLocked(session string, visit func(card ClarifyCard))
	RandomHex(n int) string
	RelayInDoubt(err error) bool

	OrphanLocked(card ClarifyCard) bool
	EndPreparedIf(card ClarifyCard, status, reason, text string, guard func(*Prepared) bool) bool
	ArmStaleTimer(card ClarifyCard)

	// TurnCardsLocked visits every non-nil prepared card of one machine/session
	// while holding the fleet mutex. The visit runs under that lock, so the
	// Locked resume/state helpers the flow calls stay non-reentrant.
	TurnCardsLocked(machine, session string, visit func(card ClarifyCard))

	ShowCard(ix proto.Interaction)
	ArmPendingReminder(ix proto.Interaction)
}

// ClarifySend is one prepared question delivery: the root builds the wire params
// (which stay out of the durable package) and sends them. StartRun launches the
// Feishu channel watcher when a run was built and the delivery is accepted.
type ClarifySend interface {
	Send(ctx context.Context) error
	StartRun()
	RunID() string
}

// ClarifyFlow is the stateless home of the clarification orchestration. The
// exported alias follows the package's application-record convention.
type clarifyFlow struct{}

// ClarifyFlow is the root package's name for the clarification flow.
type ClarifyFlow = clarifyFlow

// DetachPreparedGen moves an unanswered card out of its initial synchronous
// wait into the retained waiting window. See the root doc comment for the full
// race rationale; the body is a verbatim move behind the port seam.
func (f ClarifyFlow) DetachPreparedGen(p ClarifyPort, card ClarifyCard, gen uint64, expireOnError bool) bool {
	// A scheduled task's own conversation has nobody present to continue the turn
	// between rounds. Let its detachable card expire at the initial window instead
	// of retaining a needs-you session that makes every later round skip as busy.
	// Classification reads settings and the schedule book, so it runs without mu.
	p.FleetLock()
	ix := card.IxPtr()
	detachable, machineID, sessionID := ix.Detachable, ix.MachineID, ix.SessionID
	p.FleetUnlock()
	if detachable && p.DispatchConversationScheduled(context.Background(), machineID, sessionID) {
		return false
	}
	for {
		p.FleetLock()
		a := card.Prepared()
		if a == nil || a.OneShot || a.Terminal || card.Claimed() || !p.CardCurrent(card) || a.Clarified || a.Paused ||
			a.DecisionGen != gen || a.Caller.Err() != nil {
			p.FleetUnlock()
			return false
		}
		if attempt := a.Attempt; attempt != nil {
			p.FleetUnlock()
			<-attempt.Done
			continue
		}
		// Taken like a first question: no other attempt starts until this one ends.
		attempt := &ClarifyAttempt{Done: make(chan struct{}), First: true}
		a.Attempt = attempt
		snapshot := *card.IxPtr()
		hasDurable := a.Durable != nil
		p.FleetUnlock()

		deadline := time.Now().Add(p.WaitingWindow()).UTC()
		var waitingUntil time.Time
		if snapshot.Resumable && (snapshot.Detachable || hasDurable) {
			waitingUntil = deadline
		}
		err := p.StartApprovalJournal(context.Background(), snapshot, waitingUntil)
		if err == nil {
			err = p.UpdateInteractionDeadline(context.Background(), snapshot.ID, snapshot.CreatedAt, deadline)
			if err == nil && hasDurable {
				err = p.UpdatePreparedExpiry(context.Background(), card, deadline)
			}
			if err != nil {
				// approvalJournalStarted succeeded, so balance its new entry before
				// this card expires. A failed start already removed that entry.
				p.JournalAborted(context.Background(), snapshot)
			}
		}
		p.FleetLock()
		ended := a.Terminal || card.Claimed() || !p.CardCurrent(card)
		stale := a.DecisionGen != gen
		if err != nil || ended || stale || a.Caller.Err() != nil {
			if err != nil {
				a.Attempt = nil
				close(attempt.Done)
				p.FleetUnlock()
				if expireOnError {
					p.Logf("approval %s: could not keep the unanswered card waiting, it expires: %v", snapshot.ID, err)
				} else {
					p.Logf("approval %s: could not detach waiting card on owner message, keeping initial wait: %v", snapshot.ID, err)
				}
				return false
			}
			// Keep a.attempt held while rolling back the unused journal entry so a
			// waiting resolvePreparedAnswer cannot race approvalJournalApplying with
			// approvalJournalAborted.
			p.FleetUnlock()
			p.JournalAborted(context.Background(), snapshot)
			p.FleetLock()
			a.Attempt = nil
			close(attempt.Done)
			p.FleetUnlock()
			return ended || stale // ended/superseded meanwhile: nothing more to do; its caller gone: it expires as before
		}
		a.Attempt = nil
		close(attempt.Done)
		a.Clarified, a.Waiting = true, true
		card.IxPtr().ExpiresAt = deadline
		a.DecisionDeadline = deadline
		snapshot = *card.IxPtr()
		if a.DecisionTimer != nil {
			a.DecisionTimer.Stop()
		}
		a.DecisionGen++
		nextGen := a.DecisionGen
		a.DecisionTimer = time.AfterFunc(p.WaitingWindow(), func() { f.ExpirePreparedGen(p, card, nextGen) })
		// Re-arm the stale timer through the root callback so the existing wrapper
		// keeps its claim/identity guards.
		p.ArmStaleTimer(card)
		p.FleetUnlock()
		p.ShowCard(snapshot) // the apps keep the card, with its new deadline
		p.ArmPendingReminder(snapshot)
		close(a.Release)
		return true
	}
}

// ExpirePrepared is the test/timer entry that reads the card's current
// generation under the lock and then runs the generation-guarded expiry.
func (f ClarifyFlow) ExpirePrepared(p ClarifyPort, card ClarifyCard) {
	p.FleetLock()
	var gen uint64
	if card != nil && card.Prepared() != nil {
		gen = card.Prepared().DecisionGen
	}
	p.FleetUnlock()
	f.ExpirePreparedGen(p, card, gen)
}

// ExpirePreparedGen is the generation-guarded end of an initial decision window.
// It mirrors the root expirePreparedGen body behind the same port seam.
func (f ClarifyFlow) ExpirePreparedGen(p ClarifyPort, card ClarifyCard, gen uint64) {
	p.FleetLock()
	a := card.Prepared()
	if a == nil || a.DecisionGen != gen {
		p.FleetUnlock()
		return
	}
	ix := card.IxPtr()
	orphaned := false
	if ix.Resumable && a.Durable == nil && !a.Clarified && !card.Claimed() && p.CardCurrent(card) && a.Caller.Err() != nil {
		// The disconnect and initial-wait callbacks can race. Start the same
		// reconnect grace here when the caller has gone but awaitPrepared has not
		// yet observed it; a clarified card no longer has a caller to reconnect.
		orphaned = p.OrphanLocked(card)
	}
	p.FleetUnlock()
	if orphaned {
		// The initial-wait and reconnect-grace timers share the card. While the
		// hook is detached, only the orphan timer may end it; a reconnect updates
		// prepared.caller and lets a later initial wait complete normally.
		return
	}
	if f.DetachPreparedGen(p, card, gen, true) {
		return
	}
	p.EndPreparedIf(card, "expired", "", "", func(a *Prepared) bool {
		return !a.Paused && a.DecisionGen == gen
	})
}

// StartPreparedTimer arms the initial decision wait after the card is registered
// and announced. It is a verbatim move behind the ClarifyPort seam.
func (f ClarifyFlow) StartPreparedTimer(p ClarifyPort, card ClarifyCard) {
	p.FleetLock()
	a := card.Prepared()
	if a == nil || a.Terminal || card.Claimed() || !p.CardCurrent(card) || a.Paused || a.Clarified {
		p.FleetUnlock()
		return
	}
	ix := card.IxPtr()
	if p.PersistentOwnerProposal(*ix) {
		if a.DecisionTimer != nil {
			a.DecisionTimer.Stop()
			a.DecisionTimer = nil
		}
		a.DecisionGen++
		p.FleetUnlock()
		return
	}
	if !ix.ExpiresAt.IsZero() {
		a.DecisionDeadline = ix.ExpiresAt
	}
	if a.DecisionDeadline.IsZero() {
		p.FleetUnlock()
		return
	}
	if a.DecisionTimer != nil {
		a.DecisionTimer.Stop()
	}
	a.DecisionGen++
	gen := a.DecisionGen
	wait := max(0, time.Until(a.DecisionDeadline))
	if !a.OneShot {
		wait = min(wait, a.Op.InitialWaitOr(p.InitialWait()))
	}
	a.DecisionTimer = time.AfterFunc(wait, func() {
		f.ExpirePreparedGen(p, card, gen)
	})
	detachNow := !a.OneShot && a.OwnerSpoke && ix.Detachable && !card.Orphaned() && a.Caller.Err() == nil
	a.OwnerSpoke = false
	p.FleetUnlock()
	if detachNow {
		go f.DetachPreparedGen(p, card, gen, false)
	}
}

// ClarifyAt delivers verbatim owner text to the exact originating conversation.
// It is a verbatim move of the root clarifyAt behind the ClarifyPort seam; the
// ordering and dedupe/attempt invariants are unchanged.
func (f ClarifyFlow) ClarifyAt(p ClarifyPort, ctx context.Context, id, text, clientMsgID string, origin *ClarificationOrigin, expected *time.Time) error {
	if err := ValidateClarifyQuestion(text); err != nil {
		return err
	}
	if clientMsgID == "" {
		clientMsgID = "approval-question-" + id + "-" + p.RandomHex(6)
	}
	originKey := ClarificationOriginKey(origin)

	p.FleetLock()
	card := p.CardByID(id)
	if card == nil {
		p.FleetUnlock()
		return ErrClarifyUnavailable
	}
	if expected != nil && !card.IxPtr().CreatedAt.Equal(*expected) {
		p.FleetUnlock()
		return ErrClarifyUnavailable
	}
	a := card.Prepared()
	if a == nil || !card.IxPtr().CanClarify {
		p.FleetUnlock()
		return ErrClarifyUnavailable
	}
	if old, ok := a.Deliveries[clientMsgID]; ok {
		p.FleetUnlock()
		if old.Text != text || old.OriginKey != originKey {
			return errors.New("client_msg_id was already used for a different question")
		}
		return nil
	}
	if a.Terminal || card.Claimed() {
		p.FleetUnlock()
		return ErrClarifyUnavailable
	}
	if running := a.Attempt; running != nil {
		p.FleetUnlock()
		<-running.Done
		if running.ClientMsgID == clientMsgID {
			if running.Text != text || running.OriginKey != originKey {
				return errors.New("client_msg_id was already used for a different question")
			}
			return running.Err
		}
		return f.ClarifyAt(p, ctx, id, text, clientMsgID, origin, expected)
	}
	if a.DetachedWaitElapsedLocked(p.PersistentOwnerProposal(*card.IxPtr()), time.Now()) {
		gen := a.DecisionGen
		p.FleetUnlock()
		f.ExpirePreparedGen(p, card, gen)
		return ErrClarifyUnavailable
	}
	attempt := &ClarifyAttempt{Done: make(chan struct{}), First: !a.Clarified,
		ClientMsgID: clientMsgID, Text: text, OriginKey: originKey}
	var waitingUntil time.Time
	if card.IxPtr().Detachable && a.Waiting && a.QuestionSeq == 0 {
		waitingUntil = a.DecisionDeadline
	}
	a.Attempt = attempt
	ix := *card.IxPtr()
	p.FleetUnlock()

	if attempt.First {
		if err := p.JournalStarted(ctx, ix); err != nil {
			return f.FinishClarifyAttempt(p, card, attempt, nil, err)
		}
	}

	// Validate the exact destination before changing expiry or releasing the
	// tool. SendParams rejects a missing/ended conversation; no main-chat fallback.
	send, err := p.PrepareClarifySend(ctx, ix, text, clientMsgID, id, origin)
	if err != nil {
		return f.FinishClarifyAttempt(p, card, attempt, nil, err)
	}
	// A clarification needs process-local turn and pause state. Clear the wait
	// marker before sending it, and restore it after a definite rejection.
	if !waitingUntil.IsZero() {
		if err := p.JournalStarted(ctx, ix); err != nil {
			return f.FinishClarifyAttempt(p, card, attempt, nil, err)
		}
	}
	p.UserSpoke(ctx, ix.MachineID, ix.SessionID)
	if ix.Private {
		// The owner's question starts a new turn after the original Just me turn
		// may have ended. Mark that answer turn before dispatch, not at its end.
		p.JustMeSent(ix.MachineID, ix.SessionID)
	}
	p.FleetLock()
	attempt.Sending = true
	p.FleetUnlock()
	err = send.Send(ctx)
	if err != nil && !p.RelayInDoubt(err) {
		if !waitingUntil.IsZero() {
			err = errors.Join(err, p.StartApprovalJournal(context.Background(), ix, waitingUntil))
		}
		return f.FinishClarifyAttempt(p, card, attempt, nil, err)
	}
	if err != nil {
		// The request may already have been accepted. Rolling back into a blocked
		// tool call could strand that owner message behind it, so the card moves
		// fail-closed into Clarifying and the stable delivery ID deduplicates a
		// retry instead.
		p.Logf("approval %s: question delivery outcome uncertain; retaining the pending card: %v", id, err)
		err = nil
	}
	return f.FinishClarifyAttempt(p, card, attempt, send, nil)
}

// FinishClarifyAttempt records one question's delivery result and advances the
// clarify/turn state machine. It is a verbatim move of the root method.
func (f ClarifyFlow) FinishClarifyAttempt(p ClarifyPort, card ClarifyCard, attempt *ClarifyAttempt, send ClarifySend, err error) error {
	p.FleetLock()
	a := card.Prepared()
	attempt.Err = err
	release := false
	var tell proto.Interaction
	tellDeadline := false
	if err == nil && !a.Terminal && !card.Claimed() && p.CardCurrent(card) {
		prevAccepted := a.AcceptedSeq
		release = attempt.First && !a.Clarified
		a.Clarified = true
		a.QuestionSeq++
		a.AcceptedSeq = a.QuestionSeq
		ix := card.IxPtr()
		working := p.PrevWorking(ix.MachineID, ix.SessionID)
		if attempt.TurnEnded {
			a.TurnActive = false
			a.AnsweredSeq = max(a.AnsweredSeq, a.AcceptedSeq)
		} else if attempt.TurnStarted {
			a.TurnActive = true
			a.TurnSeq = a.AcceptedSeq
		} else if working && !a.TurnActive && a.AnsweredSeq == prevAccepted {
			// Headless assistant sessions remain StatusWorking through waitPreparedCard/waitDetachedCard
			// and either steer the owner's question into the running turn (Codex) or coalesce the
			// tool-turn end and answer-turn start inside notifySessionsSoon (Claude), emitting only
			// StatusWorking -> StatusDone with no intermediate stopped edge.
			a.TurnActive = true
			a.TurnSeq = a.AcceptedSeq
		}
		a.Deliveries[attempt.ClientMsgID] = ClarifyDelivery{Text: attempt.Text, OriginKey: attempt.OriginKey}
		if runID := send.RunID(); runID != "" {
			if a.ChannelRuns == nil {
				a.ChannelRuns = map[string]bool{}
			}
			a.ChannelRuns[runID] = true
		}
		tellDeadline = p.PausePreparedLocked(card)
		p.ArmStaleTimer(card)
		tell = *card.IxPtr()
	} else if err == nil {
		err = ErrClarifyUnavailable
		attempt.Err = err
	}
	finalErr := attempt.Err
	a.Attempt = nil
	if !a.Terminal && !card.Claimed() && p.CardCurrent(card) {
		if ix, ok := p.ResumePreparedLocked(card); ok {
			tell, tellDeadline = ix, true
		}
	}
	close(attempt.Done)
	ix := *card.IxPtr()
	p.FleetUnlock()

	if tellDeadline {
		p.ShowCard(tell)
	}
	if finalErr != nil && attempt.First {
		p.JournalAborted(context.Background(), ix)
	}
	if send != nil && finalErr == nil {
		send.StartRun()
	}
	if release {
		close(a.Release)
	}
	if finalErr == nil {
		f.DetachPendingOnOwnerMessage(p, ix.MachineID, ix.SessionID)
	}
	return finalErr
}
