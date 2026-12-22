// Persona: layer application

package approvaldurable

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ResolvePort is what the resolve/terminal flow takes from the root. It extends
// ClarifyPort with the history, journal, burst and caller-finish effects that
// only the Service can perform. Both are local seams; the Host width test counts
// only an interface literally named Host.
type ResolvePort interface {
	ClarifyPort

	Durable() *Component
	AlreadyAnswered(id, status string, kept proto.Resolution) error
	// TerminalError builds the root's typed terminal receipt for a structured
	// ended reason (HTTP 410 code/reason/localized copy).
	TerminalError(notice TerminalNotice) error

	JournalApplying(ctx context.Context, ix proto.Interaction) error
	KeepAlways(ix proto.Interaction, r proto.Resolution)

	RecordEndOccurrenceStrictBy(ix proto.Interaction, status, by string, kept *proto.Resolution) error
	RecordEndBy(id, status, by string, kept *proto.Resolution)
	JournalFinished(ctx context.Context, ix proto.Interaction, status, text string, finalized bool)
	// JournalAborted retires a withdrawn occurrence without a deliverable result
	// (#35551): a withdrawn card must not bounce a self-relay outcome.
	JournalAborted(ctx context.Context, ix proto.Interaction)
	// ClearCardNotice drops a transient coordination notice once its card ends
	// (#35658), so a later render never resurfaces it.
	ClearCardNotice(id string, createdAt time.Time)

	ChannelsEnded(ix proto.Interaction, kept *proto.Resolution)
	CardBurstResolved(ctx context.Context, ix proto.Interaction, kept proto.Resolution, status string)
	InteractionResolvedSoon(ctx context.Context, ix proto.Interaction, r proto.Resolution, status string)

	FinishPending(card ClarifyCard)
}

// ResolveFlow is the stateless home of prepared-answer resolution and terminal
// publication. The exported alias follows the package's application-record
// convention.
type resolveFlow struct{}

// ResolveFlow is the root package's name for the resolve/terminal flow.
type ResolveFlow = resolveFlow

// ResolvePreparedAnswerAt claims once, rechecks and applies through the retained
// owner operation, then records the honest terminal outcome. In particular it
// never treats clarification, a proxy answer or a remembered grant as Allow.
//
// It is a verbatim move of the root resolvePreparedAnswerAt behind ResolvePort;
// the root passes the nil-safe expectation matcher and the authorization
// presence as plain values so the durable package never names root types.
func (f ResolveFlow) ResolvePreparedAnswerAt(p ResolvePort, ctx context.Context, card ClarifyCard,
	r proto.Resolution, remember, authorized bool, matches func(proto.Interaction) bool) error {
	ix := *card.IxPtr()
	// A dead non-resumable caller cannot execute this card. Retire it before
	// validating fields so a delayed cleanup never turns its stale Allow into 502.
	if f.EndPreparedIfBy(p, card, "cancelled", "caller_gone", "The caller stopped waiting; nothing was executed.", func(a *Prepared) bool {
		live := *card.IxPtr()
		return matches(live) && !live.Resumable && !a.Clarified && a.Caller != nil && a.Caller.Err() != nil
	}, "") {
		// EndPreparedIfBy recorded the structured caller_gone receipt; return the
		// same typed terminal error a concurrent click would replay.
		if notice := card.Prepared().TerminalErr; notice != nil {
			return p.TerminalError(*notice)
		}
		return fmt.Errorf("interaction %s is %w", ix.ID, ErrNotPending)
	}
	if authorized || r.Remembered {
		// Other prepared operations still require a fresh owner decision. A
		// detachable command is the narrow exception: before release its original
		// hook executes once under the new Always rule; after release Apply only
		// records a no-retry covered outcome and creates no grant.
		if authorized || !ix.Detachable {
			return errors.New("a standing or remembered authorization cannot approve a prepared card")
		}
	}
	if !EditedAnswerAllowed(ix, r) {
		return ErrInvalidEditedAnswer
	}
	if err := ValidateSenderSelection(ix, r); err != nil {
		return err
	}
	p.FleetLock()
	sourceFacts := SourceFacts(card.Prepared())
	p.FleetUnlock()
	if err := outboundvoice.ValidateVoiceGateResolution(ix, r, sourceFacts); err != nil {
		return err
	}
	for _, field := range ix.Fields {
		if r.Allow != nil && *r.Allow && !field.Optional && strings.TrimSpace(r.Values[field.Key]) == "" {
			return fmt.Errorf("%w: %w", ErrMissingInteractionField, i18n.Err("hub-hub.fill_in", i18n.Args{"field": field.Label}))
		}
	}
	r.Values = DeclaredValues(ix, r.Values)
	r = cardanswer.Honest(ix, r)
	drQuarantined := r.UserAllowed() && p.Hello(ctx).Assistant.DRQuarantine

	p.FleetLock()
	ix = *card.IxPtr()
	if card.HandedToOwner() && r.AnsweredBy == proto.AnsweredByAssistant {
		p.FleetUnlock()
		return ErrCardHandedToOwner
	}
	if !matches(ix) {
		p.FleetUnlock()
		return fmt.Errorf("interaction %s is %w", ix.ID, ErrNotPending)
	}
	a := card.Prepared()
	if !p.CardCurrent(card) || a.Terminal || card.Claimed() {
		// A concurrent terminal claim may still be publishing. Wait for its
		// broadcast before replaying so the second click returns the truthful
		// terminal receipt rather than a typed-nil or a half-written outcome.
		if a.Terminal && card.Resolved() != nil {
			done := card.Resolved()
			p.FleetUnlock()
			select {
			case <-done:
			case <-ctx.Done():
				return ctx.Err()
			}
			p.FleetLock()
			a = card.Prepared()
		}
		if notice := a.TerminalErr; notice != nil {
			p.FleetUnlock()
			return p.TerminalError(*notice)
		}
		kept := r
		if res := card.Resolution(); res != nil {
			kept = *res
		}
		status := textfmt.CmpOr(a.FinalStatus, cardanswer.EndStatus(kept))
		told := cardanswer.Redacted(ix, kept)
		p.FleetUnlock()
		return p.AlreadyAnswered(ix.ID, status, told)
	}
	if attempt := a.Attempt; attempt != nil {
		p.FleetUnlock()
		<-attempt.Done
		return f.ResolvePreparedAnswerAt(p, ctx, card, r, remember, authorized, matches)
	}
	if now, persistent := time.Now(), p.PersistentOwnerProposal(ix); a.DetachedWaitElapsedLocked(persistent, now) || a.OneShotElapsedLocked(ix.ExpiresAt, persistent, now) {
		// The original deadline can elapse while a stored row is being read.
		// A delayed timer must not extend the owner's execution authority.
		gen := a.DecisionGen
		p.FleetUnlock()
		ClarifyFlow{}.ExpirePreparedGen(p, card, gen)
		return fmt.Errorf("interaction %s is %w", ix.ID, ErrNotPending)
	}
	if drQuarantined {
		p.FleetUnlock()
		return ErrDRQuarantined
	}
	card.SetClaimed(true)
	rCopy := r
	card.SetResolution(&rCopy)
	card.SetEndedBy(textfmt.CmpOr(cardanswer.EndedBy("", &r), db.EndedBy(ctx))) // for the history: who answered (recordEndBy)
	if card.Resolved() == nil {
		card.SetResolved(make(chan struct{}))
	}
	a.Terminal = true
	clarified := a.Clarified
	caller := a.Caller
	a.StopTimersLocked()
	p.FleetUnlock()

	status := cardanswer.EndStatus(r)
	a.ReportStatus = status
	text := textfmt.CmpOr(a.Op.Unanswered, prompts.RenderSettingUnanswered())
	var applyErr error
	var endedNotice *TerminalNotice
	switch {
	case r.UserDenied():
		a.ReportStatus = "denied"
		text = textfmt.CmpOr(a.Op.Denied, "The user declined the change: nothing changed.")
		if note := outboundtext.SanitizeOwnerDenyNote(r.Message, cardpolicy.ClarifyQuestionRunes); note != "" {
			text += " Owner note: " + note
		}
		p.Durable().Finish(ctx, ix, a.Durable, db.PreparedApprovalDenied)
	case r.UserAllowed():
		a.ReportStatus = "resolved"
		applyCtx := ctx
		if !clarified {
			// Before clarification the original caller still owns the apply, as
			// before this coordinator existed. Its cancellation must keep the old
			// no-caller/no-change behavior; after clarification that caller has
			// legitimately returned, so the final owner action supplies the ctx.
			applyCtx = caller
			if err := caller.Err(); err != nil {
				status = "cancelled"
				a.ReportStatus = "cancelled"
				r = proto.Resolution{Dismiss: true, Reason: "caller_gone"}
				text = fmt.Sprintf("The change was approved after its caller stopped waiting: nothing changed (%v).", err)
				endedNotice = TerminalNoticeFor(ix, status, r, nil)
				p.Durable().Finish(ctx, ix, a.Durable, db.PreparedApprovalCancelled)
				break
			}
		}
		if a.Durable != nil && (a.Durable.Private() || ix.Private) && r.Remembered {
			applyErr = fmt.Errorf("%w: private approval requires a fresh owner decision", approvalops.ErrNotApplied)
		}
		if applyErr == nil && a.Durable != nil {
			applyErr = p.Durable().Claim(ctx, ix, a.Durable)
		}
		if applyErr == nil && clarified {
			if err := p.JournalApplying(ctx, ix); err != nil {
				if errors.Is(err, ErrExecutionUncertain) {
					// The earlier apply may already have executed. Preserve its honest
					// failure and keep applyErr non-nil so no grant or standing rule is
					// created; the ordinary ErrNotApplied cancellation must not rewrite it.
					applyErr = err
				} else {
					applyErr = fmt.Errorf("%w: the approval journal could not record execution: %v", approvalops.ErrNotApplied, err)
				}
			}
		}
		if applyErr == nil {
			// UserAllowed is checked by the coordinator, and the owner operation
			// rechecks current state immediately before its one apply.
			text, applyErr = a.Op.Apply(applyCtx, r)
		}
		if applyErr != nil {
			// #35653/#35658: one canonical classifier maps stale/withdrawn/
			// not-applied/uncertain apply errors to status, text, the 410 receipt
			// and the durable finish state. It lives in this package so the root
			// and the flow cannot drift.
			var code, reason, finishState string
			var msg error
			status, a.ReportStatus, r, text, code, reason, msg, finishState, applyErr = ClassifyPreparedApplyError(applyErr, r, fleetview.EndedError)
			if code != "" {
				endedNotice = &TerminalNotice{
					ID: ix.ID, Status: status, Code: code, Reason: reason, Msg: msg,
					Kept: cardanswer.Redacted(ix, r),
				}
			}
			if finishState != "" {
				p.Durable().Finish(ctx, ix, a.Durable, finishState)
			}
		} else {
			p.Durable().Finish(ctx, ix, a.Durable, db.PreparedApprovalCompleted)
		}
	case r.Allow != nil:
		// An assistant/supervisor-attributed Allow is neither an owner Allow nor
		// an owner Deny. It ends without executing the retained operation.
		a.ReportStatus = "cancelled"
		text = textfmt.CmpOr(a.Op.Unanswered, "The approval ended without a fresh owner Allow; nothing changed.")
		p.Durable().Finish(ctx, ix, a.Durable, db.PreparedApprovalCancelled)
	default:
		p.Durable().Finish(ctx, ix, a.Durable, db.PreparedApprovalCancelled)
	}

	p.FleetLock()
	ix = *card.IxPtr()
	if ix.Detachable && clarified && r.UserAllowed() && applyErr == nil {
		// A late detached Allow records a continuation grant, not permission to
		// replay the original hook. Only grant consumption may return this call's
		// execution Allow (approval_detached.go enforces that distinction).
		r.ApprovalID = ix.ID
	}
	a.Outcome = approvalops.Outcome{Text: text}
	a.Err = applyErr
	a.Result = r
	a.FinalStatus = status
	a.TerminalErr = endedNotice
	card.SetResolution(&r)
	card.SetAnswered(r.AnsweredBy, r.Reason)
	card.SetExpired(false)
	p.FleetUnlock()
	f.FinishPrepared(p, card, status)
	if remember && applyErr == nil && r.UserAllowed() {
		p.KeepAlways(ix, r)
	}
	if endedNotice != nil {
		return p.TerminalError(*endedNotice)
	}
	return nil
}

// EndPreparedIfBy arbitrates with an in-flight question and rechecks guard after
// that attempt finishes. A stale decision/pause timer therefore cannot end a
// card whose state changed while its callback was waiting. It returns whether
// this call actually won and finished the card.
func (f ResolveFlow) EndPreparedIfBy(p ResolvePort, card ClarifyCard, status, reason, text string,
	guard func(*Prepared) bool, by string) bool {
	for {
		p.FleetLock()
		a := card.Prepared()
		if a == nil || a.Terminal || card.Claimed() || !p.CardCurrent(card) {
			p.FleetUnlock()
			return false
		}
		if attempt := a.Attempt; attempt != nil {
			p.FleetUnlock()
			<-attempt.Done
			continue
		}
		if guard != nil && !guard(a) {
			p.FleetUnlock()
			return false
		}
		if text == "" {
			if status == "expired" {
				text = "The approval window ended before the owner answered; nothing was executed."
			} else {
				text = textfmt.CmpOr(a.Op.Unanswered, prompts.RenderSettingUnanswered())
			}
		}
		if by != "" {
			// Only the lifecycle call that wins the terminal claim may replace an
			// already-claimed answer's attribution.
			card.SetEndedBy(by)
		}
		a.Terminal = true
		a.FinalStatus = status
		card.SetClaimed(true)
		card.SetExpired(status == "expired")
		a.StopTimersLocked()
		r := proto.Resolution{Dismiss: true, Reason: reason}
		a.TerminalErr = TerminalNoticeFor(*card.IxPtr(), status, r, nil)
		a.Result = r
		card.SetResolution(&r)
		a.Outcome = approvalops.Outcome{Text: text}
		if card.Resolved() == nil {
			card.SetResolved(make(chan struct{}))
		}
		p.FleetUnlock()
		f.FinishPrepared(p, card, status)
		return true
	}
}

// FinishPrepared publishes one terminal state and hands the original caller its
// result if it is still waiting. The durable result journal is updated before
// the card disappears, so a restart cannot silently lose the outcome.
func (f ResolveFlow) FinishPrepared(p ResolvePort, card ClarifyCard, status string) error {
	p.FleetLock()
	a := card.Prepared()
	if a == nil || a.Finished {
		p.FleetUnlock()
		return nil
	}
	a.Finished = true
	if a.FinalStatus == "" {
		a.FinalStatus = status
	}
	r := a.Result
	clarified := a.Clarified
	ix := *card.IxPtr()
	if status == "expired" && !clarified {
		// The original tool call is still waiting, so its result is the one place
		// to identify the expired interaction. A clarified card instead uses its
		// existing durable journal below; starting another delivery would duplicate it.
		a.Outcome.Text = cardpolicy.ApprovalResultTextWithSummary(ix.ID, status, cardpolicy.SafeInteractionSummary(ix), a.Outcome.Text)
	}
	text := a.Outcome.Text
	journalStatus := a.ReportStatus
	if journalStatus == "" {
		journalStatus = status
	}
	by := card.EndedBy()
	resolved := card.Resolved()
	done := card.Done()
	p.FleetUnlock()

	if a.Op.Discard != nil {
		go a.Op.Discard(context.Background(), journalStatus)
	}
	p.ClearCardNotice(ix.ID, ix.CreatedAt)
	if a.Durable != nil {
		p.Durable().Finish(context.Background(), ix, a.Durable, TerminalState(journalStatus))
	}
	var kept *proto.Resolution
	if status != "expired" {
		told := cardanswer.Redacted(ix, r)
		kept = &told
	}
	if status == "expired" || by == "" {
		by = cardanswer.EndedBy(status, kept)
	}
	var historyErr error
	if clarified {
		historyErr = p.RecordEndOccurrenceStrictBy(ix, status, by, kept)
		if historyErr != nil {
			p.Logf("record approval occurrence outcome: %v", historyErr)
		}
	} else {
		p.RecordEndBy(ix.ID, status, by, kept)
	}
	if clarified {
		if status == "cancelled" && r.Dismiss && r.Reason == proto.DismissedWithdrawn {
			// #35551: a withdrawn card is aborted, not finalized as a deliverable
			// result, so the self-relay does not bounce it back. #35653 only aborts
			// once the terminal occurrence was recorded; a failed history write keeps
			// the recovery journal able to retry.
			if historyErr == nil {
				p.JournalAborted(context.Background(), ix)
			}
		} else {
			// The delivery drain retries an unfinalized occurrence before it can hand
			// off or remove this result. A failed history write therefore cannot leave
			// a pending row behind without its recovery journal.
			p.JournalFinished(context.Background(), ix, journalStatus, text, historyErr == nil)
		}
	}
	if kept != nil {
		p.ChannelsEnded(ix, kept)
		p.CardBurstResolved(context.Background(), ix, *kept, status)
		p.InteractionResolvedSoon(context.Background(), ix, *kept, status)
	}
	if resolved != nil {
		close(resolved)
	}
	select {
	case done <- r:
	default:
	}
	p.FinishPending(card)
	return historyErr
}
