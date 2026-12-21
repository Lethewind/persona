package assistant

import (
	"context"
	"errors"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errApprovalClarifying = approvaldurable.ErrApprovalClarifying
	errClarifyUnavailable = approvaldurable.ErrClarifyUnavailable
	// clarifyFlow is the stateless clarify orchestration moved to the durable
	// package (#34788). It takes the per-Service port, so no Service field is needed.
	clarifyFlow = approvaldurable.ClarifyFlow{}
	// resolveFlow is the stateless resolve/terminal orchestration moved to durable.
	resolveFlow = approvaldurable.ResolveFlow{}
	// clarificationPauseBudget is cumulative per card, not per question.
	clarificationPauseBudget = 24 * time.Hour
	// clarifyQuestionRunes is the root name for the cardpolicy validation bound
	// (#34788); the deny-note sanitizer and white-box tests name it here.
	clarifyQuestionRunes = cardpolicy.ClarifyQuestionRunes
	// approvalInitialWait bounds how long a prepared tool call holds its conversation's turn before returning the
	// non-final waiting result. The owner still has the much longer waiting window to answer the retained card.
	approvalInitialWait = 75 * time.Second
	// approvalWaitingWindow is how long a prepared card stays pending after the original tool call returned unanswered.
	approvalWaitingWindow = 24 * time.Hour
	// approvalStaleNoticeAfter is how old a drafted prepared approval card must be before showing its drafted-age notice.
	approvalStaleNoticeAfter = cardpolicy.DraftAgeAfter
)

// ClarifyCard adapts the fleet pending card to approvaldurable.ClarifyCard.
// The pointer to ix keeps in-place deadline mutations faithful under fleet.mu.
func (p *pending) IxPtr() *proto.Interaction           { return &p.ix }
func (p *pending) Prepared() *approvaldurable.Prepared { return p.prepared }
func (p *pending) Claimed() bool                       { return p.claimed }
func (p *pending) SetClaimed(v bool)                   { p.claimed = v }
func (p *pending) Orphaned() bool                      { return p.orphaned != nil }
func (p *pending) HandedToOwner() bool                 { return p.handedToOwner }
func (p *pending) Resolution() *proto.Resolution       { return p.resolution }
func (p *pending) SetResolution(r *proto.Resolution)   { p.resolution = r }
func (p *pending) Resolved() chan struct{}             { return p.resolved }
func (p *pending) SetResolved(c chan struct{})         { p.resolved = c }
func (p *pending) Done() chan proto.Resolution         { return p.done }
func (p *pending) EndedBy() string                     { return p.endedBy }
func (p *pending) SetEndedBy(v string)                 { p.endedBy = v }
func (p *pending) Expired() bool                       { return p.expired }
func (p *pending) SetExpired(v bool)                   { p.expired = v }
func (p *pending) SetAnswered(by, reason string)       { p.answeredBy, p.answeredReason = by, reason }

// waitPreparedCard registers an authoritative prepared approval. The original
// caller returns either its final tool result or, on the first accepted
// question, a non-final Clarifying outcome while the card stays pending.
func (s *Service) waitPreparedCard(ctx context.Context, ix proto.Interaction, op approvalops.Operation) (approvalops.Outcome, error) {
	if reservedCard(ix) || ix.Kind != proto.IxPermission || op.Apply == nil {
		return approvalops.Outcome{}, errClarifyUnavailable
	}
	if proto.InternalMaintenanceApproval(ix) {
		approvaldurable.NotifyOnRegistered(ctx)
		return s.waitOneShotPreparedCard(ctx, ix, op)
	}
	if out, ok, err := s.tryAutonomousPreparedCard(ctx, &ix, &op); ok {
		return out, err
	}
	if !s.preparedCardHasLiveOrigin(ctx, ix.MachineID, ix.SessionID) {
		approvaldurable.NotifyOnRegistered(ctx)
		return s.waitOneShotPreparedCard(ctx, ix, op)
	}
	state := &approvaldurable.Prepared{Op: op, Caller: ctx, Release: make(chan struct{}), Deliveries: map[string]approvaldurable.ClarifyDelivery{}}
	ix.CanClarify = true
	_, err := s.waitInteractionPrepared(ctx, s.ownCard(ctx, ix), state)
	if errors.Is(err, errApprovalClarifying) {
		s.fleet.mu.Lock()
		waiting := state.Waiting
		s.fleet.mu.Unlock()
		if waiting {
			return approvalops.Outcome{Clarifying: true, Text: approvalops.WaitingText}, nil
		}
		return approvalops.Outcome{Clarifying: true, Text: approvalops.ClarifyingText}, nil
	}
	if err != nil {
		return approvalops.Outcome{}, err
	}
	if state.Err != nil {
		return approvalops.Outcome{}, state.Err
	}
	return state.Outcome, nil
}

func (s *Service) preparedCardHasLiveOrigin(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" {
		return false
	}
	if err := s.conversationAvailable(ctx, machine, session); err == nil {
		s.fleet.mu.Lock()
		_, listed := s.fleet.prev[machine][session]
		s.fleet.mu.Unlock()
		if !listed {
			if _, ok := s.session(ctx, machine, session); !ok {
				return false
			}
		}
	}
	return true
}

// publishDetachedPreparedCard registers and announces an already-frozen prepared approval card
// once after background async composition finishes (clarified=true, waiting=true, closed release,
// 24h approvalWaitingWindow). The caller must have pre-written the approval journal entry with
// fixedCreatedAt before returning to the tool caller so crash/restart recovery remains lossless.
func (s *Service) publishDetachedPreparedCard(ctx context.Context, ix proto.Interaction, op approvalops.Operation, fixedCreatedAt time.Time) error {
	if reservedCard(ix) || ix.Kind != proto.IxPermission || op.Apply == nil {
		return errClarifyUnavailable
	}
	if s.fleetOn() {
		s.restoreInteractions(ctx)
	}
	unlockAdmission := s.lockInteractionAdmission(ix.ID)
	admissionHeld := true
	releaseAdmission := func() {
		if admissionHeld {
			admissionHeld = false
			unlockAdmission()
		}
	}
	defer releaseAdmission()
	ix = screencard.CleanTitle(s.ownCard(ctx, ix))
	ix.CanClarify, ix.NoHandBack = true, true
	ix.Private = ix.Private || s.justMeNow(ix.MachineID, ix.SessionID)
	ix.CreatedAt = fixedCreatedAt
	deadline := time.Now().Add(approvalWaitingWindow).UTC()
	ix.ExpiresAt = deadline
	if !ix.MirrorMain {
		if _, ok := s.mainApprovalMirror(ctx, ix); ok {
			ix.MirrorMain = true
		}
	}
	ix = s.bindInteractionTodo(ctx, ix)
	var durable *approvalops.Durable
	if op.Durable != nil {
		defer s.approvalDurable().ClearComposing(ix.ID)
		d, ok, promErr := s.approvalDurable().PromoteOrPersist(ctx, ix, op, s.physicalAliases)
		if promErr != nil {
			return promErr
		}
		if ok {
			durable = d
			ix.Resumable = true
		}
	}
	if burst := s.cardBurstTracker().Observe(s.cardBurstScope(ctx, ix), ix); burst.Tripped() {
		if res, ok := burst.FailClosedResolution(ix); ok {
			s.approvalDurable().Finish(ctx, ix, durable, db.PreparedApprovalCancelled)
			s.noteCardBurstTripped(ix, burst)
			return errors.New(res.Message)
		}
	} else if note := burst.CoalesceNote(); note != "" {
		ix.Reason = strings.TrimSpace(ix.Reason + " " + note)
	}
	var waitingUntil time.Time
	if ix.Resumable && durable != nil {
		waitingUntil = deadline
	}
	if err := s.startApprovalJournal(ctx, ix, waitingUntil); err != nil {
		s.approvalDurable().Finish(ctx, ix, durable, db.PreparedApprovalCancelled)
		return err
	}
	release := make(chan struct{})
	close(release)
	state := &approvaldurable.Prepared{
		Op: op, Durable: durable, Caller: s.runCtx(), Release: release,
		Deliveries: map[string]approvaldurable.ClarifyDelivery{}, Clarified: true, Waiting: true, DecisionDeadline: deadline,
	}
	p := &pending{ix: ix, done: make(chan proto.Resolution, 1), resolved: make(chan struct{}), prepared: state, deadlineChanged: make(chan struct{}, 1)}
	var replaced *pending
	for {
		s.fleet.mu.Lock()
		var attempt *approvaldurable.ClarifyAttempt
		replaced, attempt = s.replaceClarifiedProposalLocked(ix, op.Replacement)
		if attempt != nil {
			s.fleet.mu.Unlock()
			<-attempt.Done
			continue
		}
		s.ixMapLocked()[ix.ID] = p
		state.DecisionGen++
		gen := state.DecisionGen
		state.DecisionTimer = time.AfterFunc(max(0, time.Until(deadline)), func() { s.expirePreparedGen(p, gen) })
		s.armPreparedStaleTimerLocked(p)
		s.fleet.mu.Unlock()
		break
	}
	if replaced != nil {
		s.finishPrepared(replaced, "cancelled")
	}
	s.record(ix)
	releaseAdmission()
	s.fleet.mu.Lock()
	stillPending := s.fleet.interactions[ix.ID] == p && !p.claimed && !p.prepared.Terminal
	s.fleet.mu.Unlock()
	if stillPending {
		s.announce(ix)
		s.armPendingReminder(ix)
	}
	return nil
}

// replaceClarifiedProposalLocked delegates the superseded-proposal scan to
// approvaldurable/replace_flow.go (#34788). The caller holds fleet.mu.
func (s *Service) replaceClarifiedProposalLocked(ix proto.Interaction, replacement string) (*pending, *approvaldurable.ClarifyAttempt) {
	cards := make([]approvaldurable.ClarifyCard, 0, len(s.fleet.interactions))
	for _, old := range s.fleet.interactions {
		cards = append(cards, old)
	}
	card, attempt := clarifyFlow.ReplaceClarifiedProposal(cards, ix, replacement)
	if card == nil {
		return nil, attempt
	}
	return card.(*pending), attempt
}

// awaitPrepared releases only the original tool call on clarification. Final
// resolution, expiry and replacement still finish the interaction normally.
// Every waiter listens to the broadcast, never the one-shot p.done: a snapshot
// waiter cannot steal the original caller's terminal result. An auxiliary
// snapshot waiter's cancellation detaches only that waiter; the original
// caller owns the prepared operation's cancellation lifecycle.
func (s *Service) awaitPrepared(ctx context.Context, p *pending, auxiliary bool) (proto.Resolution, error) {
	return resolveFlow.AwaitPrepared(resolvePortFor(s), ctx, p, auxiliary)
}

// startPreparedTimer is called after the card is registered and announced.
func (s *Service) startPreparedTimer(p *pending) {
	clarifyFlow.StartPreparedTimer(clarifyPortFor(s), p)
}

func (s *Service) expirePrepared(p *pending) {
	if p == nil {
		return
	}
	clarifyFlow.ExpirePrepared(clarifyPortFor(s), p)
}

func (s *Service) expirePreparedGen(p *pending, gen uint64) {
	if p == nil {
		return
	}
	clarifyFlow.ExpirePreparedGen(clarifyPortFor(s), p, gen)
}

func (s *Service) detachPreparedGen(p *pending, gen uint64, expireOnError bool) bool {
	return clarifyFlow.DetachPreparedGen(clarifyPortFor(s), p, gen, expireOnError)
}

func stopPreparedTimersLocked(a *approvaldurable.Prepared) {
	a.StopTimersLocked()
}

// armPreparedStaleTimerLocked schedules a silent card refresh at the next whole-hour mark
// after CreatedAt (starting at approvalStaleNoticeAfter) so live clients and the hub's cached
// pending card show an up-to-date "Drafted X hours ago" notice without sending a second push.
func (s *Service) armPreparedStaleTimerLocked(p *pending) {
	if p == nil || p.prepared == nil || p.claimed {
		return
	}
	p.prepared.ArmStaleTimerLocked(p.ix.CreatedAt, p.ix.Secret, approvalStaleNoticeAfter,
		persistentOwnerProposal(p.ix), time.Now(), func() { s.refreshPreparedStaleness(p) })
}

func (s *Service) refreshPreparedStaleness(p *pending) {
	if p == nil {
		return
	}
	s.fleet.mu.Lock()
	a := p.prepared
	if a == nil || a.Terminal || p.claimed || s.fleet.interactions[p.ix.ID] != p {
		s.fleet.mu.Unlock()
		return
	}
	ix := p.displayInteraction()
	s.armPreparedStaleTimerLocked(p)
	s.fleet.mu.Unlock()
	s.show(ix)
}

func (s *Service) withPreparedStaleness(ix proto.Interaction) proto.Interaction {
	if ix.Kind != proto.IxPermission || !ix.CanClarify || ix.CreatedAt.IsZero() || ix.Secret {
		return ix
	}
	lang := i18n.Default
	if s != nil && s.hub != nil {
		lang = s.lang(context.Background())
	}
	if s != nil && ix.ToolName == "message_send" {
		if notice := s.approvalDurable().CardNotice(ix.ID, ix.CreatedAt); notice != "" {
			ix = cardpolicy.ApplyCoordinationNotice(ix, lang, notice)
		}
	}
	return approvaldurable.ApplyStalenessNotice(ix, lang, time.Now())
}

type clarifyingCardKey struct{}

func withClarifyingCard(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, clarifyingCardKey{}, id)
}

func clarifyingCardOf(ctx context.Context) string {
	id, _ := ctx.Value(clarifyingCardKey{}).(string)
	return id
}

// detachPendingApprovalsOnOwnerMessage moves any unanswered Detachable approval
// card for (machine, session) out of its initial synchronous wait into the
// retained approvalWaitingWindow state so the blocked tool call releases the
// turn promptly for the owner's new message. The scan moved to
// approvaldurable/owner_detach_flow.go (#34788); this is the root delegate.
func (s *Service) detachPendingApprovalsOnOwnerMessage(machine, session string) {
	clarifyFlow.DetachPendingOnOwnerMessage(clarifyPortFor(s), machine, session)
}

// approvalNudgeDeadline returns the live effective deadline for a card the Lark
// sweep is about to nudge. A question pauses that deadline; completed pauses have
// already moved the published deadline by their cumulative duration. Reading the
// prepared interaction here also follows an implementation that extends its window.
func (s *Service) approvalNudgeDeadline(ix proto.Interaction) (time.Time, bool) {
	return clarifyFlow.NudgeDeadline(clarifyPortFor(s), ix)
}

// The pause/resume/arm-budget locked transitions moved to
// approvaldurable/pause_flow.go (#34788); the clarifyPort adapters call them
// with the root's mutable clarificationPauseBudget so white-box budget tests
// keep overriding the window.

// clarificationTurnStarted associates the new turn with questions accepted
// before it started. The original approval turn does not count. The scan moved
// to approvaldurable/turn_flow.go (#34788); this is the root delegate.
func (s *Service) clarificationTurnStarted(machine, session string) {
	clarifyFlow.TurnStarted(clarifyPortFor(s), machine, session)
}

func (s *Service) clarificationTurnEndedSync(machine, session string) []proto.Interaction {
	return clarifyFlow.TurnEndedSync(clarifyPortFor(s), machine, session)
}

func (s *Service) clarificationTurnEnded(machine, session string) {
	clarifyFlow.TurnEnded(clarifyPortFor(s), machine, session)
}

func validateClarifyQuestion(text string) error {
	return approvaldurable.ValidateClarifyQuestion(text)
}

// clarify delivers verbatim owner text to the exact originating conversation.
// Validation has no side effects. A final answer racing delivery waits for the
// attempt, so exactly one of clarification and that answer claims the next
// state. Different questions submitted concurrently are processed in order;
// only a replay of the same delivery is deduplicated.
func (s *Service) clarify(ctx context.Context, id, text, clientMsgID string, origin *approvaldurable.ClarificationOrigin) error {
	return s.clarifyAt(ctx, id, text, clientMsgID, origin, nil)
}

func (s *Service) clarifyAt(ctx context.Context, id, text, clientMsgID string, origin *approvaldurable.ClarificationOrigin, expected *time.Time) error {
	return clarifyFlow.ClarifyAt(clarifyPortFor(s), ctx, id, text, clientMsgID, origin, expected)
}

// clarifySendHandle keeps the wire params (a root map) and the optional Feishu
// run on the root side of the durable ClarifySend seam.
type clarifySendHandle struct {
	s       *Service
	machine string
	params  map[string]any
	run     *channel.Run
}

func (h *clarifySendHandle) Send(ctx context.Context) error {
	return h.s.sendOnce(ctx, h.machine, h.params)
}

func (h *clarifySendHandle) StartRun() {
	if h.run != nil {
		h.s.startChannelRun(h.run)
	}
}

func (h *clarifySendHandle) RunID() string {
	if h.run != nil {
		return h.run.ID
	}
	return ""
}

// prepareClarifySend builds the exact conversation send params and, for a
// Feishu origin, the channel watcher run. The param map stays in the root.
func (s *Service) prepareClarifySend(ctx context.Context, ix proto.Interaction, text, clientMsgID, id string, origin *approvaldurable.ClarificationOrigin) (approvaldurable.ClarifySend, error) {
	questionParams := map[string]any{"session_id": ix.SessionID, "text": text, "client_msg_id": clientMsgID}
	if token := assistantwire.ClarificationProofOf(ctx); token != "" {
		questionParams[assistantwire.ClarificationProofParam] = token
		questionParams[assistantwire.ClarificationInteractionParam] = id
	}
	params, err := s.SendParams(withClarifyingCard(ctx, id), SendParams{MachineID: ix.MachineID, SessionID: ix.SessionID, Params: questionParams, VerbatimText: true})
	if err != nil {
		return nil, err
	}
	var run *channel.Run
	if origin != nil && origin.Channel == channel.Feishu {
		// Base is captured before the owner's message, as for every channel run:
		// the watcher must read this question's answer, not an older turn.
		base := s.lastBase(ctx, ix.MachineID, ix.SessionID)
		run = &channel.Run{ID: "approval-" + id + "-" + randomHex(4), Channel: channel.Feishu,
			MachineID: ix.MachineID, SessionID: ix.SessionID, TargetKind: channel.TargetConversation,
			ReplyTo: origin.MessageID, Started: time.Now().UTC(), Base: base.seq, BaseHistory: base.history,
			MsgIDs: []string{clientMsgID}, Ext: map[string]string{"clarify": id, "chat": origin.ChatID}}
	}
	return &clarifySendHandle{s: s, machine: ix.MachineID, params: params, run: run}, nil
}

// clarificationChannelEnded resumes expiry after this Lark answer has either
// been delivered or its failure has been reported. Other overlapping answers
// keep their own entries and continue to hold the pause.
func (s *Service) clarificationChannelEnded(id, runID string) {
	clarifyFlow.ChannelEnded(clarifyPortFor(s), id, runID)
}

type approvalEndHandledKey struct{}

// approvalAnswerTurnStarted/Ended are small indirections used by Service's turn
// events and tests.
func (s *Service) approvalAnswerTurnStarted(r SessionRef) {
	s.clarificationTurnStarted(r.MachineID, r.SessionID)
}
func (s *Service) approvalAnswerTurnEndedSync(r SessionRef) []proto.Interaction {
	return s.clarificationTurnEndedSync(r.MachineID, r.SessionID)
}
func (s *Service) approvalAnswerTurnEnded(r SessionRef) {
	s.clarificationTurnEnded(r.MachineID, r.SessionID)
}
